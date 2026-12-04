package main

import (
	"bytes"
	"context"
	"crypto/md5"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"flag"
	"fmt"
	"io"
	"log"
	"math/big"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

// ============================================================================
// 1. Mock Alibaba Cloud OSS V4 Server
// ============================================================================

type ossObject struct {
	Key         string
	ContentType string
	Data        []byte
	ETag        string
	UpdatedAt   time.Time
}

type multipartUpload struct {
	Key         string
	ContentType string
	Parts       map[int][]byte
}

type mockOSSServer struct {
	mu      sync.RWMutex
	objects map[string]*ossObject
	uploads map[string]*multipartUpload
	seq     int
}

func newMockOSSServer() *mockOSSServer {
	return &mockOSSServer{
		objects: make(map[string]*ossObject),
		uploads: make(map[string]*multipartUpload),
	}
}

func (m *mockOSSServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.Header().Set("Access-Control-Allow-Methods", "GET, PUT, POST, DELETE, HEAD, OPTIONS")
	w.Header().Set("Access-Control-Allow-Headers", "*")
	w.Header().Set("Access-Control-Expose-Headers", "ETag")
	if r.Method == http.MethodOptions {
		w.WriteHeader(http.StatusNoContent)
		return
	}

	if r.URL.Path == "/_health" {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok\n"))
		return
	}
	if r.URL.Path == "/_objects" {
		m.handleListObjects(w)
		return
	}

	// Validate OSS V4 auth presence on real object operations.
	q := r.URL.Query()
	hasHeaderAuth := strings.HasPrefix(r.Header.Get("Authorization"), "OSS4-HMAC-SHA256 ")
	hasQueryAuth := q.Get("x-oss-signature-version") == "OSS4-HMAC-SHA256" && q.Get("x-oss-signature") != ""
	if !hasHeaderAuth && !hasQueryAuth {
		http.Error(w, "missing OSS4-HMAC-SHA256 signature", http.StatusForbidden)
		return
	}

	key := strings.TrimLeft(r.URL.Path, "/")
	if key == "" {
		http.Error(w, "empty object key", http.StatusBadRequest)
		return
	}

	switch r.Method {
	case http.MethodPost:
		if _, isInit := q["uploads"]; isInit {
			m.handleInitMultipart(w, r, key)
			return
		}
		if uploadID := q.Get("uploadId"); uploadID != "" {
			m.handleCompleteMultipart(w, r, key, uploadID)
			return
		}
		http.Error(w, "unsupported POST", http.StatusBadRequest)

	case http.MethodPut:
		if uploadID := q.Get("uploadId"); uploadID != "" {
			m.handleUploadPart(w, r, uploadID, q.Get("partNumber"))
			return
		}
		m.handlePutObject(w, r, key)

	case http.MethodGet, http.MethodHead:
		m.handleGetObject(w, r, key)

	case http.MethodDelete:
		m.mu.Lock()
		delete(m.objects, key)
		m.mu.Unlock()
		w.WriteHeader(http.StatusNoContent)

	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

func (m *mockOSSServer) handleListObjects(w http.ResponseWriter) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	type item struct {
		Key         string `json:"key"`
		Size        int    `json:"size"`
		ContentType string `json:"content_type"`
		ETag        string `json:"etag"`
	}
	items := make([]item, 0, len(m.objects))
	for _, o := range m.objects {
		items = append(items, item{
			Key:         o.Key,
			Size:        len(o.Data),
			ContentType: o.ContentType,
			ETag:        o.ETag,
		})
	}
	sort.Slice(items, func(i, j int) bool { return items[i].Key < items[j].Key })
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"count":   len(items),
		"objects": items,
	})
}

func (m *mockOSSServer) handlePutObject(w http.ResponseWriter, r *http.Request, key string) {
	data, err := io.ReadAll(io.LimitReader(r.Body, 128<<20))
	if err != nil {
		http.Error(w, "read error", http.StatusInternalServerError)
		return
	}
	sum := md5.Sum(data)
	etag := hex.EncodeToString(sum[:])
	ct := r.Header.Get("Content-Type")
	if ct == "" {
		ct = "application/octet-stream"
	}
	m.mu.Lock()
	m.objects[key] = &ossObject{
		Key:         key,
		ContentType: ct,
		Data:        data,
		ETag:        etag,
		UpdatedAt:   time.Now().UTC(),
	}
	m.mu.Unlock()
	w.Header().Set("ETag", `"`+etag+`"`)
	w.WriteHeader(http.StatusOK)
}

func (m *mockOSSServer) handleGetObject(w http.ResponseWriter, r *http.Request, key string) {
	m.mu.RLock()
	obj, ok := m.objects[key]
	m.mu.RUnlock()
	if !ok {
		http.Error(w, "NoSuchKey", http.StatusNotFound)
		return
	}
	w.Header().Set("Content-Type", obj.ContentType)
	w.Header().Set("ETag", `"`+obj.ETag+`"`)
	w.Header().Set("Content-Length", strconv.Itoa(len(obj.Data)))
	w.WriteHeader(http.StatusOK)
	if r.Method == http.MethodGet {
		_, _ = w.Write(obj.Data)
	}
}

func (m *mockOSSServer) handleInitMultipart(w http.ResponseWriter, r *http.Request, key string) {
	m.mu.Lock()
	m.seq++
	uploadID := fmt.Sprintf("mock-mp-%06d", m.seq)
	m.uploads[uploadID] = &multipartUpload{
		Key:         key,
		ContentType: r.Header.Get("Content-Type"),
		Parts:       make(map[int][]byte),
	}
	m.mu.Unlock()

	type initResult struct {
		XMLName  xml.Name `xml:"InitiateMultipartUploadResult"`
		Bucket   string   `xml:"Bucket"`
		Key      string   `xml:"Key"`
		UploadID string   `xml:"UploadId"`
	}
	out, _ := xml.Marshal(initResult{
		Bucket:   strings.Split(r.Host, ".")[0],
		Key:      key,
		UploadID: uploadID,
	})
	w.Header().Set("Content-Type", "application/xml")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(out)
}

func (m *mockOSSServer) handleUploadPart(w http.ResponseWriter, r *http.Request, uploadID, partNumStr string) {
	partNum, err := strconv.Atoi(partNumStr)
	if err != nil || partNum <= 0 {
		http.Error(w, "invalid partNumber", http.StatusBadRequest)
		return
	}
	data, err := io.ReadAll(io.LimitReader(r.Body, 64<<20))
	if err != nil {
		http.Error(w, "read error", http.StatusInternalServerError)
		return
	}
	sum := md5.Sum(data)
	etag := hex.EncodeToString(sum[:])

	m.mu.Lock()
	up, ok := m.uploads[uploadID]
	if ok {
		up.Parts[partNum] = data
	}
	m.mu.Unlock()
	if !ok {
		http.Error(w, "NoSuchUpload", http.StatusNotFound)
		return
	}
	w.Header().Set("ETag", `"`+etag+`"`)
	w.WriteHeader(http.StatusOK)
}

func (m *mockOSSServer) handleCompleteMultipart(w http.ResponseWriter, r *http.Request, key, uploadID string) {
	raw, _ := io.ReadAll(io.LimitReader(r.Body, 4<<20))
	var req struct {
		Parts []struct {
			PartNumber int    `xml:"PartNumber"`
			ETag       string `xml:"ETag"`
		} `xml:"Part"`
	}
	_ = xml.Unmarshal(raw, &req)

	m.mu.Lock()
	up, ok := m.uploads[uploadID]
	if !ok {
		m.mu.Unlock()
		http.Error(w, "NoSuchUpload", http.StatusNotFound)
		return
	}
	delete(m.uploads, uploadID)

	var partNums []int
	if len(req.Parts) > 0 {
		for _, p := range req.Parts {
			partNums = append(partNums, p.PartNumber)
		}
	} else {
		for pn := range up.Parts {
			partNums = append(partNums, pn)
		}
	}
	sort.Ints(partNums)

	var buf bytes.Buffer
	for _, pn := range partNums {
		buf.Write(up.Parts[pn])
	}
	finalData := buf.Bytes()
	sum := md5.Sum(finalData)
	etag := hex.EncodeToString(sum[:])
	ct := up.ContentType
	if ct == "" {
		ct = "application/octet-stream"
	}
	m.objects[key] = &ossObject{
		Key:         key,
		ContentType: ct,
		Data:        finalData,
		ETag:        etag,
		UpdatedAt:   time.Now().UTC(),
	}
	m.mu.Unlock()

	type completeResult struct {
		XMLName xml.Name `xml:"CompleteMultipartUploadResult"`
		Key     string   `xml:"Key"`
		ETag    string   `xml:"ETag"`
	}
	out, _ := xml.Marshal(completeResult{
		Key:  key,
		ETag: `"` + etag + `"`,
	})
	w.Header().Set("Content-Type", "application/xml")
	w.Header().Set("ETag", `"`+etag+`"`)
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(out)
}

// ============================================================================
// 2. Mock OIDC Provider (RS256 + PKCE S256 + Discovery + JWKS)
// ============================================================================

type oidcUser struct {
	Sub   string `json:"sub"`
	Email string `json:"email"`
	Name  string `json:"name"`
}

type oidcAuthCode struct {
	ClientID      string
	RedirectURI   string
	Nonce         string
	CodeChallenge string
	User          oidcUser
	ExpiresAt     time.Time
}

type mockOIDCServer struct {
	issuer      string
	kid         string
	privKey     *rsa.PrivateKey
	mu          sync.Mutex
	codes       map[string]oidcAuthCode
	tokens      map[string]oidcUser
	defaultUser oidcUser
}

func newMockOIDCServer(issuer string, defaultUser oidcUser) (*mockOIDCServer, error) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		return nil, err
	}
	return &mockOIDCServer{
		issuer:      strings.TrimRight(issuer, "/"),
		kid:         "yapper-ci-oidc-key-1",
		privKey:     key,
		codes:       make(map[string]oidcAuthCode),
		tokens:      make(map[string]oidcUser),
		defaultUser: defaultUser,
	}, nil
}

func (m *mockOIDCServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/_health":
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok\n"))
	case "/_set-user":
		if r.Method != http.MethodPost {
			http.Error(w, "POST required", http.StatusMethodNotAllowed)
			return
		}
		var u oidcUser
		if err := json.NewDecoder(r.Body).Decode(&u); err != nil || u.Email == "" {
			http.Error(w, "invalid user json", http.StatusBadRequest)
			return
		}
		if u.Sub == "" {
			u.Sub = "oidc-" + u.Email
		}
		if u.Name == "" {
			u.Name = u.Email
		}
		m.mu.Lock()
		m.defaultUser = u
		m.mu.Unlock()
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "user": u})
	case "/.well-known/openid-configuration":
		writeJSON(w, http.StatusOK, map[string]any{
			"issuer":                                m.issuer,
			"authorization_endpoint":                m.issuer + "/authorize",
			"token_endpoint":                        m.issuer + "/token",
			"jwks_uri":                              m.issuer + "/jwks.json",
			"userinfo_endpoint":                     m.issuer + "/userinfo",
			"response_types_supported":              []string{"code"},
			"subject_types_supported":               []string{"public"},
			"id_token_signing_alg_values_supported": []string{"RS256"},
			"scopes_supported":                      []string{"openid", "profile", "email"},
			"code_challenge_methods_supported":      []string{"S256"},
		})
	case "/jwks.json":
		pub := &m.privKey.PublicKey
		nBytes := pub.N.Bytes()
		eBytes := big.NewInt(int64(pub.E)).Bytes()
		writeJSON(w, http.StatusOK, map[string]any{
			"keys": []map[string]any{
				{
					"kty": "RSA",
					"use": "sig",
					"alg": "RS256",
					"kid": m.kid,
					"n":   base64.RawURLEncoding.EncodeToString(nBytes),
					"e":   base64.RawURLEncoding.EncodeToString(eBytes),
				},
			},
		})
	case "/authorize":
		m.handleAuthorize(w, r)
	case "/token":
		m.handleToken(w, r)
	case "/userinfo":
		m.handleUserInfo(w, r)
	default:
		http.NotFound(w, r)
	}
}

func (m *mockOIDCServer) handleAuthorize(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	redirectURI := q.Get("redirect_uri")
	if redirectURI == "" {
		http.Error(w, "missing redirect_uri", http.StatusBadRequest)
		return
	}
	u, err := url.Parse(redirectURI)
	if err != nil {
		http.Error(w, "invalid redirect_uri", http.StatusBadRequest)
		return
	}

	code := randomHex(16)
	m.mu.Lock()
	user := m.defaultUser
	if em := q.Get("mock_email"); em != "" {
		user.Email = em
		user.Sub = "oidc-" + em
		if nm := q.Get("mock_name"); nm != "" {
			user.Name = nm
		} else {
			user.Name = em
		}
	}
	m.codes[code] = oidcAuthCode{
		ClientID:      q.Get("client_id"),
		RedirectURI:   redirectURI,
		Nonce:         q.Get("nonce"),
		CodeChallenge: q.Get("code_challenge"),
		User:          user,
		ExpiresAt:     time.Now().UTC().Add(5 * time.Minute),
	}
	m.mu.Unlock()

	qs := u.Query()
	qs.Set("code", code)
	if st := q.Get("state"); st != "" {
		qs.Set("state", st)
	}
	u.RawQuery = qs.Encode()
	http.Redirect(w, r, u.String(), http.StatusFound)
}

func (m *mockOIDCServer) handleToken(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, "invalid form", http.StatusBadRequest)
		return
	}
	code := r.Form.Get("code")
	codeVerifier := r.Form.Get("code_verifier")
	clientID := r.Form.Get("client_id")
	if clientID == "" {
		if basicUser, _, ok := r.BasicAuth(); ok {
			clientID = basicUser
		}
	}

	m.mu.Lock()
	entry, ok := m.codes[code]
	if ok {
		delete(m.codes, code)
	}
	m.mu.Unlock()

	if !ok || time.Now().UTC().After(entry.ExpiresAt) {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid_grant"})
		return
	}
	if entry.CodeChallenge != "" {
		sum := sha256.Sum256([]byte(codeVerifier))
		got := base64.RawURLEncoding.EncodeToString(sum[:])
		if got != entry.CodeChallenge {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid_grant", "error_description": "PKCE mismatch"})
			return
		}
	}
	aud := entry.ClientID
	if aud == "" {
		aud = clientID
	}

	now := time.Now().UTC()
	claims := jwt.MapClaims{
		"iss":                m.issuer,
		"sub":                entry.User.Sub,
		"aud":                aud,
		"exp":                now.Add(time.Hour).Unix(),
		"iat":                now.Unix(),
		"nonce":              entry.Nonce,
		"email":              entry.User.Email,
		"email_verified":     true,
		"name":               entry.User.Name,
		"preferred_username": entry.User.Name,
	}
	tok := jwt.NewWithClaims(jwt.SigningMethodRS256, claims)
	tok.Header["kid"] = m.kid
	idToken, err := tok.SignedString(m.privKey)
	if err != nil {
		http.Error(w, "sign error", http.StatusInternalServerError)
		return
	}
	accessToken := "mock-oidc-at-" + randomHex(12)
	m.mu.Lock()
	m.tokens[accessToken] = entry.User
	m.mu.Unlock()

	writeJSON(w, http.StatusOK, map[string]any{
		"access_token": accessToken,
		"token_type":   "Bearer",
		"expires_in":   3600,
		"id_token":     idToken,
	})
}

func (m *mockOIDCServer) handleUserInfo(w http.ResponseWriter, r *http.Request) {
	authz := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	m.mu.Lock()
	u, ok := m.tokens[authz]
	m.mu.Unlock()
	if !ok {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"sub":   u.Sub,
		"email": u.Email,
		"name":  u.Name,
	})
}

// ============================================================================
// 3. Mock DashScope (Alibaba Cloud Bailian) Server
// ============================================================================

type mockDashScopeServer struct{}

func (m *mockDashScopeServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/_health" {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok\n"))
		return
	}
	if !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ") {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"error": map[string]any{"message": "missing bearer token"}})
		return
	}

	raw, _ := io.ReadAll(io.LimitReader(r.Body, 32<<20))
	var req map[string]any
	_ = json.Unmarshal(raw, &req)
	model, _ := req["model"].(string)
	if model == "" {
		model = "deepseek-v4.1-flash"
	}

	if strings.Contains(r.URL.Path, "multimodal-generation") {
		writeJSON(w, http.StatusOK, map[string]any{
			"output": map[string]any{
				"choices": []map[string]any{
					{
						"message": map[string]any{
							"role": "assistant",
							"content": []map[string]any{
								{"text": "Please align the team header button and verify cloud sync."},
							},
						},
					},
				},
			},
			"usage": map[string]any{"seconds": 3},
		})
		return
	}

	bodyStr := string(raw)
	isASR := strings.Contains(strings.ToLower(model), "asr") || strings.Contains(bodyStr, "input_audio") || strings.Contains(bodyStr, "audio_url")
	isOrganize := strings.Contains(bodyStr, `"attach_file_ids"`) || strings.Contains(bodyStr, "organize captured screen")
	isVision := strings.Contains(bodyStr, "image_url")

	var content string
	switch {
	case isASR:
		content = "Fix the login button alignment and update the team workspace header."
	case isOrganize:
		content = `{"summary":"Organized team feedback from CI capture.","items":[{"title":"Align login button in team header","kind":"issue","body_md":"Reproduced during automated E2E verification. Ensure the primary CTA aligns cleanly across viewport widths.","quote":"Fix the login button alignment and update the team workspace header.","severity":"medium","attach_file_ids":[]}]}`
	case isVision:
		content = "Screenshot shows the Yapper desktop workspace with sidebar navigation and item detail pane."
	default:
		content = "Fix the login button alignment and update the team workspace header."
	}

	if stream, _ := req["stream"].(bool); stream {
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-cache")
		w.WriteHeader(http.StatusOK)
		chunk1, _ := json.Marshal(map[string]any{
			"id":    "chatcmpl-ci-1",
			"model": model,
			"choices": []map[string]any{
				{"index": 0, "delta": map[string]any{"role": "assistant", "content": content}},
			},
		})
		chunk2, _ := json.Marshal(map[string]any{
			"id":      "chatcmpl-ci-1",
			"model":   model,
			"choices": []map[string]any{{"index": 0, "delta": map[string]any{}, "finish_reason": "stop"}},
			"usage":   map[string]any{"prompt_tokens": 24, "completion_tokens": 18, "total_tokens": 42},
		})
		_, _ = fmt.Fprintf(w, "data: %s\n\ndata: %s\n\ndata: [DONE]\n\n", chunk1, chunk2)
		return
	}

	usage := map[string]any{
		"prompt_tokens":     24,
		"completion_tokens": 18,
		"total_tokens":      42,
	}
	if isASR {
		usage["seconds"] = 3
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"id":    "chatcmpl-ci-mock",
		"model": model,
		"choices": []map[string]any{
			{
				"index":         0,
				"message":       map[string]any{"role": "assistant", "content": content},
				"finish_reason": "stop",
			},
		},
		"usage": usage,
	})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func randomHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func main() {
	ossAddr := flag.String("oss-addr", "127.0.0.1:9009", "listen address for mock OSS V4 server")
	oidcAddr := flag.String("oidc-addr", "127.0.0.1:9010", "listen address for mock OIDC provider")
	oidcIssuer := flag.String("oidc-issuer", "http://127.0.0.1:9010", "OIDC issuer base URL")
	dashAddr := flag.String("dashscope-addr", "127.0.0.1:9011", "listen address for mock DashScope server")
	defaultEmail := flag.String("default-email", "admin@yapper.local", "default OIDC user email")
	defaultName := flag.String("default-name", "Yapper CI Admin", "default OIDC user name")
	defaultSub := flag.String("default-sub", "oidc-ci-admin", "default OIDC user subject")
	flag.Parse()

	ossSrv := &http.Server{Addr: *ossAddr, Handler: newMockOSSServer()}
	oidcHandler, err := newMockOIDCServer(*oidcIssuer, oidcUser{
		Sub:   *defaultSub,
		Email: *defaultEmail,
		Name:  *defaultName,
	})
	if err != nil {
		log.Fatalf("init mock oidc: %v", err)
	}
	oidcSrv := &http.Server{Addr: *oidcAddr, Handler: oidcHandler}
	dashSrv := &http.Server{Addr: *dashAddr, Handler: &mockDashScopeServer{}}

	errCh := make(chan error, 3)
	for name, srv := range map[string]*http.Server{
		"mock-oss":       ossSrv,
		"mock-oidc":      oidcSrv,
		"mock-dashscope": dashSrv,
	} {
		go func(n string, s *http.Server) {
			log.Printf("[%s] listening on http://%s", n, s.Addr)
			if err := s.ListenAndServe(); err != nil && err != http.ErrServerClosed {
				errCh <- fmt.Errorf("%s: %w", n, err)
			}
		}(name, srv)
	}

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
	select {
	case err := <-errCh:
		log.Fatalf("mock service failed: %v", err)
	case sig := <-sigCh:
		log.Printf("shutting down mock services (%v)", sig)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = ossSrv.Shutdown(ctx)
	_ = oidcSrv.Shutdown(ctx)
	_ = dashSrv.Shutdown(ctx)
}
