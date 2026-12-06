package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/blurt/team-server/internal/releases"
	"github.com/blurt/team-server/internal/storage"
)

// objectStore is what publishing needs from OSS (*storage.OSSV4Client implements it).
type objectStore interface {
	PutObject(ctx context.Context, key, contentType string, data []byte) (string, error)
	GetObject(ctx context.Context, key string) ([]byte, string, error)
	InitMultipart(ctx context.Context, key, contentType string) (string, error)
	UploadPart(ctx context.Context, key, uploadID string, partNumber int, data []byte) (string, error)
	CompleteMultipart(ctx context.Context, key, uploadID string, parts []storage.CompletedPart) (string, error)
	AbortMultipart(ctx context.Context, key, uploadID string) error
}

// publisher uploads one build: artifact files → release.json → latest.json.
type publisher struct {
	store   objectStore // nil only in a dry run without credentials
	prefix  string
	out     io.Writer // manifests and the summary
	log     io.Writer // progress
	now     func() time.Time
	sleep   func(time.Duration)
	retries int

	multipartThreshold int64 // files larger than this are uploaded in parts
	partSize           int64
}

func newPublisher(store objectStore, prefix string, out, log io.Writer) *publisher {
	return &publisher{
		store: store, prefix: prefix, out: out, log: log,
		now: time.Now, sleep: time.Sleep, retries: 3,
		multipartThreshold: 32 << 20,
		partSize:           16 << 20,
	}
}

func (p *publisher) run(ctx context.Context, rel *releases.Release, files []localArtifact, dryRun bool) error {
	if err := rel.Validate(); err != nil {
		return err
	}
	// Check latest.json before uploading anything, so a doomed publish fails fast.
	latest, err := p.mergedLatest(ctx, rel)
	if err != nil {
		return err
	}
	if dryRun {
		fmt.Fprintf(p.out, "# dry run: nothing uploaded\n")
		for _, f := range files {
			fmt.Fprintf(p.out, "# would upload %s (%d bytes) to %s\n", f.File, f.Size, releases.ArtifactKey(p.prefix, rel.Channel, rel.Build, f.File))
		}
		fmt.Fprintf(p.out, "# %s\n", releases.ReleaseKey(p.prefix, rel.Channel, rel.Build))
		if err := writeJSON(p.out, rel); err != nil {
			return err
		}
		fmt.Fprintf(p.out, "# %s\n", releases.LatestKey(p.prefix, rel.Channel))
		return writeJSON(p.out, latest)
	}

	for _, f := range files {
		key := releases.ArtifactKey(p.prefix, rel.Channel, rel.Build, f.File)
		fmt.Fprintf(p.log, "uploading %s (%d bytes) to %s\n", f.File, f.Size, key)
		if err := p.upload(ctx, key, f); err != nil {
			return fmt.Errorf("upload %s: %w", f.File, err)
		}
	}
	if err := p.putJSON(ctx, releases.ReleaseKey(p.prefix, rel.Channel, rel.Build), rel); err != nil {
		return fmt.Errorf("write release.json: %w", err)
	}
	// Read latest.json again right before writing it, to keep the read-modify-write short.
	latest, err = p.mergedLatest(ctx, rel)
	if err != nil {
		return err
	}
	if err := p.putJSON(ctx, releases.LatestKey(p.prefix, rel.Channel), latest); err != nil {
		return fmt.Errorf("write latest.json: %w", err)
	}
	fmt.Fprintf(p.out, "published %s %s (build %s) to %s:", rel.Channel, rel.Version, rel.Build, p.prefix)
	for _, pl := range runPlatforms(rel) {
		fmt.Fprintf(p.out, " %s", pl)
	}
	fmt.Fprintln(p.out)
	return nil
}

// runPlatforms lists the platforms this release has artifacts for, in a fixed order.
func runPlatforms(rel *releases.Release) []string {
	var out []string
	for _, pl := range []string{releases.PlatformMacOS, releases.PlatformWindows} {
		for _, a := range rel.Artifacts {
			if a.Platform == pl {
				out = append(out, pl)
				break
			}
		}
	}
	return out
}

// mergedLatest reads the channel's latest.json (empty when absent) and points the
// platforms of this release at its build. It refuses to move a pointer backwards.
func (p *publisher) mergedLatest(ctx context.Context, rel *releases.Release) (*releases.Latest, error) {
	latest := &releases.Latest{Schema: releases.SchemaVersion, Channel: rel.Channel, Platforms: map[string]string{}}
	key := releases.LatestKey(p.prefix, rel.Channel)
	if p.store != nil {
		data, _, err := p.store.GetObject(ctx, key)
		switch {
		case errors.Is(err, storage.ErrObjectNotFound):
		case err != nil:
			return nil, fmt.Errorf("read %s: %w", key, err)
		default:
			if latest, err = releases.ParseLatest(data); err != nil {
				return nil, fmt.Errorf("existing %s is invalid, refusing to overwrite it: %w", key, err)
			}
			if latest.Channel != rel.Channel {
				return nil, fmt.Errorf("existing %s is for channel %q", key, latest.Channel)
			}
		}
	} else {
		fmt.Fprintf(p.log, "no OSS credentials: latest.json below assumes nothing is published yet\n")
	}
	for _, pl := range runPlatforms(rel) {
		if cur := latest.Platforms[pl]; cur > rel.Build {
			return nil, fmt.Errorf("%s already points %s at newer build %s; publish a build newer than that", key, pl, cur)
		}
		latest.Platforms[pl] = rel.Build
	}
	latest.Schema = releases.SchemaVersion
	latest.UpdatedAt = p.now().UTC().Truncate(time.Second)
	if err := latest.Validate(); err != nil {
		return nil, err
	}
	return latest, nil
}

func (p *publisher) putJSON(ctx context.Context, key string, v any) error {
	var buf bytes.Buffer
	if err := writeJSON(&buf, v); err != nil {
		return err
	}
	return p.retry(func() error {
		_, err := p.store.PutObject(ctx, key, "application/json", buf.Bytes())
		return err
	})
}

func (p *publisher) upload(ctx context.Context, key string, f localArtifact) error {
	ct := contentType(f.Kind)
	if f.Size <= p.multipartThreshold {
		data, err := os.ReadFile(f.Path)
		if err != nil {
			return err
		}
		if err := checkHash(data, f.SHA256); err != nil {
			return err
		}
		return p.retry(func() error {
			_, err := p.store.PutObject(ctx, key, ct, data)
			return err
		})
	}

	file, err := os.Open(f.Path)
	if err != nil {
		return err
	}
	defer file.Close()
	uploadID, err := p.store.InitMultipart(ctx, key, ct)
	if err != nil {
		return err
	}
	abort := func() {
		actx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
		defer cancel()
		if err := p.store.AbortMultipart(actx, key, uploadID); err != nil {
			fmt.Fprintf(p.log, "warning: could not abort multipart upload of %s: %v\n", key, err)
		}
	}
	h := sha256.New()
	buf := make([]byte, p.partSize)
	var parts []storage.CompletedPart
	for n := 1; ; n++ {
		read, rerr := io.ReadFull(file, buf)
		if read > 0 {
			chunk := buf[:read]
			h.Write(chunk)
			var etag string
			err := p.retry(func() error {
				var err error
				etag, err = p.store.UploadPart(ctx, key, uploadID, n, chunk)
				return err
			})
			if err != nil {
				abort()
				return fmt.Errorf("part %d: %w", n, err)
			}
			parts = append(parts, storage.CompletedPart{PartNumber: n, ETag: etag})
			fmt.Fprintf(p.log, "  part %d (%d bytes)\n", n, read)
		}
		if rerr == io.EOF || rerr == io.ErrUnexpectedEOF {
			break
		}
		if rerr != nil {
			abort()
			return rerr
		}
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != f.SHA256 {
		abort()
		return fmt.Errorf("file changed while uploading (sha256 %s, expected %s)", got, f.SHA256)
	}
	if _, err := p.store.CompleteMultipart(ctx, key, uploadID, parts); err != nil {
		abort()
		return err
	}
	return nil
}

func (p *publisher) retry(fn func() error) error {
	var err error
	for attempt := 1; attempt <= p.retries; attempt++ {
		if err = fn(); err == nil {
			return nil
		}
		if attempt < p.retries {
			fmt.Fprintf(p.log, "  retrying after error: %v\n", err)
			p.sleep(time.Duration(attempt) * 2 * time.Second)
		}
	}
	return err
}

func checkHash(data []byte, want string) error {
	sum := sha256.Sum256(data)
	if got := hex.EncodeToString(sum[:]); got != want {
		return fmt.Errorf("file changed since it was scanned (sha256 %s, expected %s)", got, want)
	}
	return nil
}

func contentType(kind string) string {
	switch kind {
	case releases.KindDMG:
		return "application/x-apple-diskimage"
	case releases.KindMSI:
		return "application/x-msi"
	case releases.KindNSIS:
		return "application/vnd.microsoft.portable-executable"
	}
	return "application/octet-stream"
}

func writeJSON(w io.Writer, v any) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	enc.SetEscapeHTML(false)
	return enc.Encode(v)
}
