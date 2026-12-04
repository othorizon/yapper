package organize

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/oklog/ulid/v2"

	"github.com/blurt/team-server/internal/collab"
	"github.com/blurt/team-server/internal/httpx"
	"github.com/blurt/team-server/internal/proxy"
	"github.com/blurt/team-server/internal/storage"
)

// CardInput describes one screenshot or voice memo card submitted for Cloud Organize.
type CardInput struct {
	Type     string  `json:"type"` // "shot" | "voice" | "text"
	Text     string  `json:"text,omitempty"`
	Said     string  `json:"said,omitempty"`
	Kind     string  `json:"kind,omitempty"`
	FileID   string  `json:"file_id,omitempty"`
	MarkedID string  `json:"marked_file_id,omitempty"`
	VoiceID  string  `json:"voice_file_id,omitempty"`
	TimeSec  float64 `json:"t,omitempty"`
}

// KeyframeInput describes one recording keyframe already uploaded to OSS.
type KeyframeInput struct {
	FileID  string  `json:"file_id"`
	TimeSec float64 `json:"t"`
}

// TimeRange is a segment within a recording in seconds.
type TimeRange struct {
	Start float64 `json:"start"`
	End   float64 `json:"end"`
}

// JobInput is sent by clients to POST /api/v1/organize/jobs.
type JobInput struct {
	RequestID   string          `json:"request_id,omitempty"`
	JobType     string          `json:"job_type"` // "cards" | "recording"
	ProjectID   *string         `json:"project_id,omitempty"`
	Language    string          `json:"language,omitempty"`
	Transcript  string          `json:"transcript,omitempty"`
	VideoFileID string          `json:"video_file_id,omitempty"`
	SessionID   string          `json:"session_id,omitempty"`
	SplitItems  *bool           `json:"split_items,omitempty"`
	Keyframes   []KeyframeInput `json:"keyframes,omitempty"`
	Cards       []CardInput     `json:"cards,omitempty"`
	TakeIDs     []string        `json:"take_ids,omitempty"`
}

// JobRow represents one Cloud Organize job status record.
type JobRow struct {
	ID            string     `json:"id"`
	UserID        uuid.UUID  `json:"user_id"`
	ProjectID     *string    `json:"project_id,omitempty"`
	JobType       string     `json:"job_type"`
	Status        string     `json:"status"`
	ResultItemIDs []string   `json:"result_item_ids"`
	Summary       string     `json:"summary"`
	ErrorMessage  string     `json:"error_message,omitempty"`
	CreatedAt     time.Time  `json:"created_at"`
	FinishedAt    *time.Time `json:"finished_at,omitempty"`
}

type queuedTask struct {
	jobID  string
	userID uuid.UUID
	input  JobInput
}

// Service runs asynchronous Cloud Organize jobs using Bailian Vision + DeepSeek.
type Service struct {
	pool    *pgxpool.Pool
	proxy   *proxy.Service
	collab  *collab.Service
	storage *storage.Service
	logger  *slog.Logger

	ch       chan queuedTask
	wg       sync.WaitGroup
	stopOnce sync.Once
	stopCh   chan struct{}
}

// NewService starts the Cloud Organize worker pool.
func NewService(pool *pgxpool.Pool, proxySvc *proxy.Service, collabSvc *collab.Service, storeSvc *storage.Service, workers int, logger *slog.Logger) *Service {
	if workers <= 0 {
		workers = 2
	}
	if logger == nil {
		logger = slog.Default()
	}
	s := &Service{
		pool:    pool,
		proxy:   proxySvc,
		collab:  collabSvc,
		storage: storeSvc,
		logger:  logger,
		ch:      make(chan queuedTask, 128),
		stopCh:  make(chan struct{}),
	}
	for i := 0; i < workers; i++ {
		s.wg.Add(1)
		go s.worker()
	}
	return s
}

// Stop drains active organize workers cleanly.
func (s *Service) Stop() {
	s.stopOnce.Do(func() { close(s.stopCh) })
	s.wg.Wait()
}

// Submit creates a queued organize_jobs row and dispatches it asynchronously.
func (s *Service) Submit(ctx context.Context, userID uuid.UUID, in JobInput) (*JobRow, error) {
	if in.JobType != "cards" && in.JobType != "recording" {
		return nil, errors.New("job_type must be cards or recording")
	}
	if in.ProjectID != nil && *in.ProjectID != "" && *in.ProjectID != "inbox" {
		acc, err := s.collab.ResolveProjectAccess(ctx, userID, *in.ProjectID)
		if err != nil {
			return nil, err
		}
		if !acc.CanWrite() {
			return nil, collab.ErrForbidden
		}
	}

	// Validate files before they reach vision or a shared item's attachments. Full
	// recordings are private and are only ever accepted in source metadata.
	for _, att := range inputAttachments(in) {
		for _, id := range []string{att.FileID, att.VoiceFileID} {
			if id == "" {
				continue
			}
			if s.storage == nil {
				return nil, collab.ErrForbidden
			}
			rec, err := s.storage.GetFileByID(ctx, id)
			if err != nil || rec.UserID != userID || rec.Status != "committed" || rec.Category == "recording" || strings.HasPrefix(rec.ContentType, "video/") {
				return nil, collab.ErrForbidden
			}
		}
	}
	id := httpx.NewULID()
	if in.RequestID != "" {
		requestID, err := ulid.ParseStrict(in.RequestID)
		if err != nil {
			return nil, errors.New("invalid organize request ID")
		}
		id = requestID.String()
	}
	inBytes, _ := json.Marshal(in)
	var projID *string
	if in.ProjectID != nil && *in.ProjectID != "" && *in.ProjectID != "inbox" {
		projID = in.ProjectID
	}

	tag, err := s.pool.Exec(ctx, `
		INSERT INTO organize_jobs (id, user_id, project_id, job_type, input_refs, status)
		VALUES ($1, $2, $3, $4, $5, 'queued')
		ON CONFLICT (id) DO NOTHING
	`, id, userID, projID, in.JobType, inBytes)
	if err != nil {
		return nil, err
	}

	if tag.RowsAffected() == 0 {
		return s.GetJob(ctx, userID, id)
	}

	task := queuedTask{jobID: id, userID: userID, input: in}
	select {
	case s.ch <- task:
	default:
		go s.runTask(context.Background(), task)
	}
	return s.GetJob(ctx, userID, id)
}

// GetJob returns one job owned by userID.
func (s *Service) GetJob(ctx context.Context, userID uuid.UUID, jobID string) (*JobRow, error) {
	var row JobRow
	var idsBytes []byte
	err := s.pool.QueryRow(ctx, `
		SELECT id, user_id, project_id, job_type, status, result_item_ids, summary, error_message, created_at, finished_at
		FROM organize_jobs WHERE id = $1 AND user_id = $2
	`, jobID, userID).Scan(
		&row.ID, &row.UserID, &row.ProjectID, &row.JobType, &row.Status,
		&idsBytes, &row.Summary, &row.ErrorMessage, &row.CreatedAt, &row.FinishedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, collab.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	row.ResultItemIDs = []string{}
	_ = json.Unmarshal(idsBytes, &row.ResultItemIDs)
	return &row, nil
}

func (s *Service) worker() {
	defer s.wg.Done()
	for {
		select {
		case task := <-s.ch:
			s.runTask(context.Background(), task)
		case <-s.stopCh:
			return
		}
	}
}

type organizedDraftItem struct {
	Title         string     `json:"title"`
	Kind          string     `json:"kind"`
	BodyMD        string     `json:"body_md"`
	Quote         string     `json:"quote"`
	Severity      string     `json:"severity"`
	Time          *TimeRange `json:"time,omitempty"`
	AttachFileIDs []string   `json:"attach_file_ids"`
}

type organizedDraft struct {
	Summary string               `json:"summary"`
	Items   []organizedDraftItem `json:"items"`
}

func coalesceSingleItem(items []organizedDraftItem) []organizedDraftItem {
	if len(items) <= 1 {
		return items
	}
	merged := items[0]
	var bodies []string
	var quotes []string
	seenFiles := make(map[string]struct{})
	var files []string
	var hasTime bool
	var minStart, maxEnd float64

	for _, it := range items {
		if b := strings.TrimSpace(it.BodyMD); b != "" {
			if len(bodies) > 0 && strings.TrimSpace(it.Title) != "" {
				bodies = append(bodies, fmt.Sprintf("### %s\n%s", strings.TrimSpace(it.Title), b))
			} else {
				bodies = append(bodies, b)
			}
		}
		if q := strings.TrimSpace(it.Quote); q != "" {
			quotes = append(quotes, q)
		}
		for _, fid := range it.AttachFileIDs {
			fid = strings.TrimSpace(fid)
			if fid == "" {
				continue
			}
			if _, ok := seenFiles[fid]; !ok {
				seenFiles[fid] = struct{}{}
				files = append(files, fid)
			}
		}
		if it.Time != nil {
			if !hasTime {
				minStart, maxEnd = it.Time.Start, it.Time.End
				hasTime = true
			} else {
				if it.Time.Start < minStart {
					minStart = it.Time.Start
				}
				if it.Time.End > maxEnd {
					maxEnd = it.Time.End
				}
			}
		}
	}
	merged.BodyMD = strings.Join(bodies, "\n\n")
	merged.Quote = strings.Join(quotes, "\n")
	merged.AttachFileIDs = files
	if hasTime {
		merged.Time = &TimeRange{Start: minStart, End: maxEnd}
	}
	return []organizedDraftItem{merged}
}

func (s *Service) runTask(ctx context.Context, task queuedTask) {
	_, _ = s.pool.Exec(ctx, `UPDATE organize_jobs SET status = 'running' WHERE id = $1`, task.jobID)

	visualNotes := s.describeImages(ctx, task.userID, task.input)
	prompt := buildOrganizePrompt(task.input, visualNotes)

	raw, _, err := s.proxy.ChatCompletion(ctx, task.userID, "", "organize", []map[string]any{
		{
			"role": "system",
			"content": `You organize captured screen recordings, screenshots, and voice memos into concise actionable team items.
Respond with valid JSON ONLY (no markdown fences):
{"summary":"1-2 sentence summary","items":[{"title":"short title","kind":"issue|task|idea|note","body_md":"structured details / repro steps","quote":"original spoken note","severity":"low|medium|high|","time":{"start":0.0,"end":10.0},"attach_file_ids":["file_id"]}]}
For screen recordings, always populate "time" (start/end seconds). Follow any single-item vs split-items instruction strictly.`,
		},
		{"role": "user", "content": prompt},
	}, 2048)

	if err != nil {
		s.failJob(ctx, task.jobID, err.Error())
		return
	}

	draft, parseErr := parseOrganizedDraft(raw)
	if parseErr != nil {
		// Graceful fallback: create a single item with the raw summary/transcript so nothing is lost.
		draft = &organizedDraft{
			Summary: "Organized capture",
			Items: []organizedDraftItem{
				{
					Title:  fallbackTitle(task.input),
					Kind:   "note",
					BodyMD: strings.TrimSpace(raw),
					Quote:  strings.TrimSpace(task.input.Transcript),
				},
			},
		}
	}

	if task.input.JobType == "recording" && task.input.SplitItems != nil && !*task.input.SplitItems && len(draft.Items) > 1 {
		draft.Items = coalesceSingleItem(draft.Items)
	}

	// Verify ownership of VideoFileID before storing it in private source_meta (never in shared attachments).
	var verifiedVideoFileID string
	if vid := strings.TrimSpace(task.input.VideoFileID); vid != "" && s.storage != nil {
		if rec, err := s.storage.GetFileByID(ctx, vid); err == nil && rec != nil && rec.UserID == task.userID && rec.Category == "recording" && rec.Status == "committed" {
			verifiedVideoFileID = vid
		}
	}

	createdIDs := make([]string, 0, len(draft.Items))
	var createErr error
	for _, d := range draft.Items {
		atts := draftAttachments(task.input, d, len(draft.Items) == 1)
		srcMeta := map[string]any{
			"organize_job_id": task.jobID,
			"job_type":        task.input.JobType,
			"take_ids":        task.input.TakeIDs,
		}
		if task.input.JobType == "recording" {
			srcMeta["source_type"] = "recording"
		}
		if sid := strings.TrimSpace(task.input.SessionID); sid != "" {
			srcMeta["session_id"] = sid
		}
		if task.input.SplitItems != nil {
			srcMeta["split"] = *task.input.SplitItems
		}
		if d.Time != nil && d.Time.End >= d.Time.Start {
			srcMeta["time"] = map[string]any{"start": d.Time.Start, "end": d.Time.End}
		}
		if verifiedVideoFileID != "" {
			srcMeta["source_video_file_id"] = verifiedVideoFileID
		}
		it, err := s.collab.CreateItem(ctx, task.userID, collab.CreateItemInput{
			ProjectID:   task.input.ProjectID,
			Kind:        normalizeKind(d.Kind),
			State:       "new",
			Title:       firstNonEmpty(d.Title, fallbackTitle(task.input)),
			BodyMD:      d.BodyMD,
			Quote:       d.Quote,
			Severity:    d.Severity,
			Attachments: atts,
			SourceMeta:  srcMeta,
		})
		if err != nil {
			createErr = err
			s.logger.Error("failed creating organized item", "job_id", task.jobID, "err", err)
			continue
		}
		createdIDs = append(createdIDs, it.ID)
	}

	if len(createdIDs) == 0 && createErr != nil {
		s.failJob(ctx, task.jobID, createErr.Error())
		return
	}
	idsBytes, _ := json.Marshal(createdIDs)
	_, _ = s.pool.Exec(ctx, `
		UPDATE organize_jobs
		SET status = 'done', result_item_ids = $2, summary = $3, finished_at = now()
		WHERE id = $1
	`, task.jobID, idsBytes, draft.Summary)
}

func inputAttachments(in JobInput) []collab.AttachmentRef {
	var atts []collab.AttachmentRef
	for _, c := range in.Cards {
		id := firstNonEmpty(c.MarkedID, c.FileID)
		a := collab.AttachmentRef{FileID: id, Kind: "frame", Text: c.Text, Note: c.Said, VoiceFileID: c.VoiceID, TimeSec: c.TimeSec}
		if id == "" || c.Type == "voice" {
			a.FileID, a.Kind, a.VoiceFileID = firstNonEmpty(c.VoiceID, id), "voice", ""
		}
		if a.FileID != "" {
			atts = append(atts, a)
		}
	}
	for _, k := range in.Keyframes {
		if k.FileID != "" {
			atts = append(atts, collab.AttachmentRef{FileID: k.FileID, Kind: "frame", TimeSec: k.TimeSec})
		}
	}
	return atts
}

func draftAttachments(in JobInput, item organizedDraftItem, single bool) []collab.AttachmentRef {
	wanted := make(map[string]bool)
	for _, id := range item.AttachFileIDs {
		wanted[strings.TrimSpace(id)] = true
	}
	var out []collab.AttachmentRef
	for _, a := range inputAttachments(in) {
		inRange := item.Time != nil && a.TimeSec >= item.Time.Start && a.TimeSec <= item.Time.End
		if wanted[a.FileID] || (in.JobType == "recording" && (single || inRange)) || (len(in.Cards) == 1 && len(item.AttachFileIDs) == 0) {
			out = append(out, a)
		}
	}
	return out
}

func (s *Service) describeImages(ctx context.Context, userID uuid.UUID, in JobInput) map[string]string {
	notes := make(map[string]string)
	if s.storage == nil || s.storage.ObjectStore() == nil || !s.storage.ObjectStore().Configured() {
		return notes
	}

	var fileIDs []string
	for _, c := range in.Cards {
		if fid := firstNonEmpty(c.MarkedID, c.FileID); fid != "" && c.Type != "voice" {
			fileIDs = append(fileIDs, fid)
		}
	}
	for _, kf := range in.Keyframes {
		if kf.FileID != "" {
			fileIDs = append(fileIDs, kf.FileID)
		}
	}
	if len(fileIDs) > 6 {
		fileIDs = fileIDs[:6]
	}

	for _, fid := range fileIDs {
		rec, err := s.storage.GetFileByID(ctx, fid)
		if err != nil || rec.UserID != userID {
			continue
		}
		data, ct, err := s.storage.ObjectStore().GetObject(ctx, rec.ObjectKey)
		if err != nil || len(data) == 0 || len(data) > 6<<20 {
			continue
		}
		if ct == "" {
			ct = "image/png"
		}
		dataURI := "data:" + ct + ";base64," + base64.StdEncoding.EncodeToString(data)
		desc, _, err := s.proxy.ChatCompletion(ctx, userID, "", "vision", []map[string]any{
			{
				"role": "user",
				"content": []map[string]any{
					{"type": "text", "text": "Briefly describe the UI, error message, highlighted ink/annotations, and key text shown in this screenshot in 2-4 concise sentences."},
					{"type": "image_url", "image_url": map[string]string{"url": dataURI}},
				},
			},
		}, 300)
		if err == nil && desc != "" {
			notes[fid] = desc
		}
	}
	return notes
}

func buildOrganizePrompt(in JobInput, visualNotes map[string]string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Job Type: %s\n", in.JobType)
	if in.JobType == "recording" && in.SplitItems != nil {
		if !*in.SplitItems {
			b.WriteString("Mode: single-item (REQUIRED: return exactly ONE item in \"items\" combining all points, steps, and key frames from this recording, with \"time\" covering the full relevant span).\n")
		} else {
			b.WriteString("Mode: split-items (split distinct topics into separate items and include accurate \"time\": {\"start\", \"end\"} in seconds for every item).\n")
		}
	}
	if in.Language != "" {
		fmt.Fprintf(&b, "Preferred Output Language: %s\n", in.Language)
	}
	if strings.TrimSpace(in.Transcript) != "" {
		fmt.Fprintf(&b, "\nTranscript:\n%s\n", strings.TrimSpace(in.Transcript))
	}
	if len(in.Cards) > 0 {
		b.WriteString("\nCaptured Cards:\n")
		for i, c := range in.Cards {
			fid := firstNonEmpty(c.MarkedID, c.FileID, c.VoiceID)
			fmt.Fprintf(&b, "- Card %d (type=%s, kind_hint=%s, t=%.1fs, file_id=%s): text=%q said=%q\n", i+1, c.Type, c.Kind, c.TimeSec, fid, c.Text, c.Said)
			if note, ok := visualNotes[fid]; ok {
				fmt.Fprintf(&b, "  Visual summary: %s\n", note)
			}
		}
	}
	if len(in.Keyframes) > 0 {
		b.WriteString("\nRecording Keyframes:\n")
		for _, kf := range in.Keyframes {
			fmt.Fprintf(&b, "- t=%.1fs file_id=%s", kf.TimeSec, kf.FileID)
			if note, ok := visualNotes[kf.FileID]; ok {
				fmt.Fprintf(&b, " -> %s", note)
			}
			b.WriteByte('\n')
		}
	}
	return b.String()
}

func parseOrganizedDraft(raw string) (*organizedDraft, error) {
	s := strings.TrimSpace(raw)
	s = strings.TrimPrefix(s, "```json")
	s = strings.TrimPrefix(s, "```")
	s = strings.TrimSuffix(s, "```")
	s = strings.TrimSpace(s)
	var d organizedDraft
	if err := json.Unmarshal([]byte(s), &d); err != nil {
		return nil, err
	}
	if len(d.Items) == 0 {
		return nil, errors.New("organize model returned zero items")
	}
	return &d, nil
}

func (s *Service) failJob(ctx context.Context, jobID, msg string) {
	_, _ = s.pool.Exec(ctx, `UPDATE organize_jobs SET status = 'failed', error_message = $2, finished_at = now() WHERE id = $1`, jobID, msg)
}

func normalizeKind(k string) string {
	switch strings.ToLower(strings.TrimSpace(k)) {
	case "issue", "task", "idea", "note", "snap", "voice":
		return strings.ToLower(strings.TrimSpace(k))
	default:
		return "note"
	}
}

func fallbackTitle(in JobInput) string {
	if in.JobType == "recording" {
		return "Screen recording summary"
	}
	for _, c := range in.Cards {
		if t := firstNonEmpty(c.Text, c.Said); t != "" {
			if len(t) > 72 {
				return t[:72] + "..."
			}
			return t
		}
	}
	return "Captured item"
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if t := strings.TrimSpace(v); t != "" {
			return t
		}
	}
	return ""
}
