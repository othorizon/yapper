package storage

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"
)

// CompletedPart identifies one uploaded multipart chunk for CompleteMultipartUpload.
type CompletedPart struct {
	PartNumber int    `json:"part_number"`
	ETag       string `json:"etag"`
}

// ErrObjectNotFound is wrapped by GetObject when the key does not exist (HTTP 404).
var ErrObjectNotFound = errors.New("object not found")

// ObjectStore abstracts Alibaba Cloud OSS V4 operations for production and unit tests.
type ObjectStore interface {
	Configured() bool
	PresignPut(key, contentType string, ttl time.Duration) (string, map[string]string, error)
	PresignGet(key string, ttl time.Duration) (string, error)
	// PresignGetWithParams is PresignGet with extra signed query parameters,
	// e.g. response-content-disposition.
	PresignGetWithParams(key string, ttl time.Duration, params map[string]string) (string, error)
	InitMultipart(ctx context.Context, key, contentType string) (string, error)
	PresignUploadPart(key, uploadID string, partNumber int, ttl time.Duration) (string, error)
	CompleteMultipart(ctx context.Context, key, uploadID string, parts []CompletedPart) (string, error)
	PutObject(ctx context.Context, key, contentType string, data []byte) (string, error)
	GetObject(ctx context.Context, key string) ([]byte, string, error)
	DeleteObject(ctx context.Context, key string) error
}

// OSSV4Client implements Alibaba Cloud OSS V4 (OSS4-HMAC-SHA256) virtual-hosted signing and HTTP calls.
type OSSV4Client struct {
	Region          string
	Endpoint        string
	Bucket          string
	AccessKeyID     string
	AccessKeySecret string
	HTTPClient      *http.Client
}

// NewOSSV4Client constructs a new OSS V4 signer/client.
func NewOSSV4Client(region, endpoint, bucket, ak, sk string) *OSSV4Client {
	return &OSSV4Client{
		Region:          normalizeAliyunRegion(region, endpoint),
		Endpoint:        strings.TrimRight(strings.TrimSpace(endpoint), "/"),
		Bucket:          strings.TrimSpace(bucket),
		AccessKeyID:     strings.TrimSpace(ak),
		AccessKeySecret: strings.TrimSpace(sk),
		HTTPClient:      &http.Client{Timeout: 60 * time.Second},
	}
}

// Configured reports whether bucket, endpoint, and credentials are set.
func (c *OSSV4Client) Configured() bool {
	return c != nil && c.Bucket != "" && c.Endpoint != "" && c.AccessKeyID != "" && c.AccessKeySecret != ""
}

func normalizeAliyunRegion(region, endpoint string) string {
	r := strings.TrimSpace(region)
	r = strings.TrimPrefix(r, "oss-")
	if r != "" {
		return r
	}
	u, err := url.Parse(endpoint)
	if err == nil {
		host := strings.ToLower(u.Hostname())
		if strings.HasPrefix(host, "oss-") && strings.HasSuffix(host, ".aliyuncs.com") {
			core := strings.TrimSuffix(strings.TrimPrefix(host, "oss-"), ".aliyuncs.com")
			core = strings.TrimSuffix(core, "-internal")
			if core != "" {
				return core
			}
		}
	}
	return "cn-hangzhou"
}

func (c *OSSV4Client) virtualHost(key string) (host, objectPath, canonicalURI string, scheme string, err error) {
	if !c.Configured() {
		return "", "", "", "", errors.New("OSS is not configured on server")
	}
	u, err := url.Parse(c.Endpoint)
	if err != nil || u.Host == "" {
		return "", "", "", "", fmt.Errorf("invalid OSS endpoint: %s", c.Endpoint)
	}
	scheme = u.Scheme
	if scheme == "" {
		scheme = "https"
	}
	host = c.Bucket + "." + u.Host
	cleanKey := strings.TrimLeft(key, "/")
	encodedKey := ossURIEncode(cleanKey, true)
	objectPath = "/" + encodedKey
	canonicalURI = "/" + ossURIEncode(c.Bucket, false) + "/" + encodedKey
	return host, objectPath, canonicalURI, scheme, nil
}

func (c *OSSV4Client) signingKey(dateStamp string) []byte {
	kDate := hmacSHA256([]byte("aliyun_v4"+c.AccessKeySecret), dateStamp)
	kRegion := hmacSHA256(kDate, c.Region)
	kService := hmacSHA256(kRegion, "oss")
	return hmacSHA256(kService, "aliyun_v4_request")
}

// PresignPut creates an OSS V4 presigned PUT URL (direct client upload).
func (c *OSSV4Client) PresignPut(key, contentType string, ttl time.Duration) (string, map[string]string, error) {
	ct := strings.TrimSpace(contentType)
	u, err := c.presign("PUT", key, ct, nil, ttl, time.Now().UTC())
	if err != nil {
		return "", nil, err
	}
	headers := map[string]string{}
	if ct != "" {
		headers["Content-Type"] = ct
	}
	return u, headers, nil
}

// PresignGet creates a short-lived OSS V4 presigned GET URL.
func (c *OSSV4Client) PresignGet(key string, ttl time.Duration) (string, error) {
	return c.presign("GET", key, "", nil, ttl, time.Now().UTC())
}

// PresignGetWithParams creates a presigned GET URL that also signs extra query
// parameters such as response-content-disposition. The x-oss-* signing
// parameters cannot be overridden.
func (c *OSSV4Client) PresignGetWithParams(key string, ttl time.Duration, params map[string]string) (string, error) {
	return c.presign("GET", key, "", params, ttl, time.Now().UTC())
}

// PresignUploadPart creates an OSS V4 presigned PUT URL for one multipart chunk.
func (c *OSSV4Client) PresignUploadPart(key, uploadID string, partNumber int, ttl time.Duration) (string, error) {
	query := map[string]string{
		"partNumber": strconv.Itoa(partNumber),
		"uploadId":   uploadID,
	}
	return c.presign("PUT", key, "", query, ttl, time.Now().UTC())
}

func (c *OSSV4Client) presign(method, key, contentType string, extraQuery map[string]string, ttl time.Duration, now time.Time) (string, error) {
	host, objectPath, canonicalURI, scheme, err := c.virtualHost(key)
	if err != nil {
		return "", err
	}
	secs := int(ttl.Seconds())
	if secs < 60 {
		secs = 60
	}
	if secs > 7*24*3600 {
		secs = 7 * 24 * 3600
	}
	dateStamp := now.Format("20060102")
	amzDate := now.Format("20060102T150405Z")
	scope := fmt.Sprintf("%s/%s/oss/aliyun_v4_request", dateStamp, c.Region)

	params := make(map[string]string, len(extraQuery)+5)
	for k, v := range extraQuery {
		params[k] = v
	}
	params["x-oss-signature-version"] = "OSS4-HMAC-SHA256"
	params["x-oss-credential"] = c.AccessKeyID + "/" + scope
	params["x-oss-date"] = amzDate
	params["x-oss-expires"] = strconv.Itoa(secs)
	params["x-oss-additional-headers"] = "host"

	canonicalQuery := buildCanonicalQuery(params)

	headersToSign := map[string]string{
		"host": host,
	}
	if ct := strings.TrimSpace(contentType); ct != "" {
		headersToSign["content-type"] = ct
	}
	headerKeys := make([]string, 0, len(headersToSign))
	for k := range headersToSign {
		headerKeys = append(headerKeys, k)
	}
	sort.Strings(headerKeys)
	var canonicalHeaders strings.Builder
	for _, k := range headerKeys {
		canonicalHeaders.WriteString(k)
		canonicalHeaders.WriteByte(':')
		canonicalHeaders.WriteString(headersToSign[k])
		canonicalHeaders.WriteByte('\n')
	}

	canonicalRequest := strings.Join([]string{
		method,
		canonicalURI,
		canonicalQuery,
		canonicalHeaders.String(),
		"host",
		"UNSIGNED-PAYLOAD",
	}, "\n")

	stringToSign := strings.Join([]string{
		"OSS4-HMAC-SHA256",
		amzDate,
		scope,
		sha256Hex([]byte(canonicalRequest)),
	}, "\n")

	sig := hex.EncodeToString(hmacSHA256(c.signingKey(dateStamp), stringToSign))
	return fmt.Sprintf("%s://%s%s?%s&x-oss-signature=%s", scheme, host, objectPath, canonicalQuery, sig), nil
}

func (c *OSSV4Client) signRequest(req *http.Request, canonicalURI string, query map[string]string, payload []byte, now time.Time) {
	_ = payload
	dateStamp := now.Format("20060102")
	amzDate := now.Format("20060102T150405Z")
	scope := fmt.Sprintf("%s/%s/oss/aliyun_v4_request", dateStamp, c.Region)
	// Alibaba Cloud OSS V4 strictly requires UNSIGNED-PAYLOAD for x-oss-content-sha256
	// (hex SHA-256 values are rejected with HTTP 400 InvalidArgument / EC 0002-00000214).
	const payloadHash = "UNSIGNED-PAYLOAD"

	req.Header.Set("x-oss-date", amzDate)
	req.Header.Set("x-oss-content-sha256", payloadHash)

	headersToSign := map[string]string{
		"host":                 req.Host,
		"x-oss-content-sha256": payloadHash,
		"x-oss-date":           amzDate,
	}
	if ct := req.Header.Get("Content-Type"); ct != "" {
		headersToSign["content-type"] = ct
	}

	keys := make([]string, 0, len(headersToSign))
	for k := range headersToSign {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	var canonicalHeaders strings.Builder
	var additional []string
	for _, k := range keys {
		canonicalHeaders.WriteString(k)
		canonicalHeaders.WriteByte(':')
		canonicalHeaders.WriteString(strings.TrimSpace(headersToSign[k]))
		canonicalHeaders.WriteByte('\n')
		if k != "content-type" && k != "content-md5" && !strings.HasPrefix(k, "x-oss-") {
			additional = append(additional, k)
		}
	}
	additionalStr := strings.Join(additional, ";")

	canonicalRequest := strings.Join([]string{
		req.Method,
		canonicalURI,
		buildCanonicalQuery(query),
		canonicalHeaders.String(),
		additionalStr,
		payloadHash,
	}, "\n")

	stringToSign := strings.Join([]string{
		"OSS4-HMAC-SHA256",
		amzDate,
		scope,
		sha256Hex([]byte(canonicalRequest)),
	}, "\n")
	sig := hex.EncodeToString(hmacSHA256(c.signingKey(dateStamp), stringToSign))

	authHeader := fmt.Sprintf("OSS4-HMAC-SHA256 Credential=%s/%s", c.AccessKeyID, scope)
	if additionalStr != "" {
		authHeader += ",AdditionalHeaders=" + additionalStr
	}
	authHeader += ",Signature=" + sig
	req.Header.Set("Authorization", authHeader)
}

// PutObject uploads bytes directly from the server to OSS (used for async voice asset archival).
func (c *OSSV4Client) PutObject(ctx context.Context, key, contentType string, data []byte) (string, error) {
	host, objectPath, canonicalURI, scheme, err := c.virtualHost(key)
	if err != nil {
		return "", err
	}
	rawURL := fmt.Sprintf("%s://%s%s", scheme, host, objectPath)
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, rawURL, bytes.NewReader(data))
	if err != nil {
		return "", err
	}
	req.Host = host
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	c.signRequest(req, canonicalURI, nil, data, time.Now().UTC())

	resp, err := c.HTTPClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", fmt.Errorf("OSS PutObject HTTP %d: %s", resp.StatusCode, string(body))
	}
	return strings.Trim(resp.Header.Get("ETag"), `"`), nil
}

// GetObject downloads an object from OSS (used internally by Cloud Organize worker).
func (c *OSSV4Client) GetObject(ctx context.Context, key string) ([]byte, string, error) {
	u, err := c.PresignGet(key, 5*time.Minute)
	if err != nil {
		return nil, "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, "", err
	}
	resp, err := c.HTTPClient.Do(req)
	if err != nil {
		return nil, "", err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 50<<20))
	if err != nil {
		return nil, "", err
	}
	if resp.StatusCode == http.StatusNotFound {
		return nil, "", fmt.Errorf("OSS GetObject %s: %w", key, ErrObjectNotFound)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, "", fmt.Errorf("OSS GetObject HTTP %d: %s", resp.StatusCode, string(data))
	}
	return data, resp.Header.Get("Content-Type"), nil
}

// DeleteObject deletes an object from OSS idempotently (200/204/404 all succeed).
func (c *OSSV4Client) DeleteObject(ctx context.Context, key string) error {
	if strings.TrimSpace(key) == "" {
		return nil
	}
	host, objectPath, canonicalURI, scheme, err := c.virtualHost(key)
	if err != nil {
		return err
	}
	rawURL := fmt.Sprintf("%s://%s%s", scheme, host, objectPath)
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, rawURL, nil)
	if err != nil {
		return err
	}
	req.Host = host
	c.signRequest(req, canonicalURI, nil, nil, time.Now().UTC())

	resp, err := c.HTTPClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound || (resp.StatusCode >= 200 && resp.StatusCode < 300) {
		return nil
	}
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	return fmt.Errorf("OSS DeleteObject HTTP %d: %s", resp.StatusCode, string(body))
}

// InitMultipart initiates an OSS multipart upload and returns UploadId.
func (c *OSSV4Client) InitMultipart(ctx context.Context, key, contentType string) (string, error) {
	host, objectPath, canonicalURI, scheme, err := c.virtualHost(key)
	if err != nil {
		return "", err
	}
	query := map[string]string{"uploads": ""}
	rawURL := fmt.Sprintf("%s://%s%s?uploads", scheme, host, objectPath)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, rawURL, nil)
	if err != nil {
		return "", err
	}
	req.Host = host
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	c.signRequest(req, canonicalURI, query, nil, time.Now().UTC())

	resp, err := c.HTTPClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", fmt.Errorf("OSS InitMultipart HTTP %d: %s", resp.StatusCode, string(body))
	}
	var out struct {
		UploadID string `xml:"UploadId"`
	}
	if err := xml.Unmarshal(body, &out); err != nil || out.UploadID == "" {
		return "", fmt.Errorf("parse OSS InitMultipart response: %w", err)
	}
	return out.UploadID, nil
}

// CompleteMultipart finalizes an OSS multipart upload and returns the final ETag.
func (c *OSSV4Client) CompleteMultipart(ctx context.Context, key, uploadID string, parts []CompletedPart) (string, error) {
	host, objectPath, canonicalURI, scheme, err := c.virtualHost(key)
	if err != nil {
		return "", err
	}
	sort.Slice(parts, func(i, j int) bool { return parts[i].PartNumber < parts[j].PartNumber })
	var buf bytes.Buffer
	buf.WriteString("<CompleteMultipartUpload>")
	for _, p := range parts {
		etag := strings.Trim(p.ETag, `"`)
		fmt.Fprintf(&buf, "<Part><PartNumber>%d</PartNumber><ETag>\"%s\"</ETag></Part>", p.PartNumber, etag)
	}
	buf.WriteString("</CompleteMultipartUpload>")
	payload := buf.Bytes()

	query := map[string]string{"uploadId": uploadID}
	rawURL := fmt.Sprintf("%s://%s%s?%s", scheme, host, objectPath, buildCanonicalQuery(query))
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, rawURL, bytes.NewReader(payload))
	if err != nil {
		return "", err
	}
	req.Host = host
	req.Header.Set("Content-Type", "application/xml")
	c.signRequest(req, canonicalURI, query, payload, time.Now().UTC())

	resp, err := c.HTTPClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", fmt.Errorf("OSS CompleteMultipart HTTP %d: %s", resp.StatusCode, string(body))
	}
	var out struct {
		ETag string `xml:"ETag"`
	}
	if err := xml.Unmarshal(body, &out); err == nil && out.ETag != "" {
		return strings.Trim(out.ETag, `"`), nil
	}
	return strings.Trim(resp.Header.Get("ETag"), `"`), nil
}

// UploadPart uploads one multipart chunk from the server (used by releases-publish)
// and returns its ETag.
func (c *OSSV4Client) UploadPart(ctx context.Context, key, uploadID string, partNumber int, data []byte) (string, error) {
	host, objectPath, canonicalURI, scheme, err := c.virtualHost(key)
	if err != nil {
		return "", err
	}
	query := map[string]string{
		"partNumber": strconv.Itoa(partNumber),
		"uploadId":   uploadID,
	}
	rawURL := fmt.Sprintf("%s://%s%s?%s", scheme, host, objectPath, buildCanonicalQuery(query))
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, rawURL, bytes.NewReader(data))
	if err != nil {
		return "", err
	}
	req.Host = host
	c.signRequest(req, canonicalURI, query, data, time.Now().UTC())

	resp, err := c.HTTPClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", fmt.Errorf("OSS UploadPart HTTP %d: %s", resp.StatusCode, string(body))
	}
	return strings.Trim(resp.Header.Get("ETag"), `"`), nil
}

// AbortMultipart cancels an unfinished multipart upload so its parts are freed.
func (c *OSSV4Client) AbortMultipart(ctx context.Context, key, uploadID string) error {
	host, objectPath, canonicalURI, scheme, err := c.virtualHost(key)
	if err != nil {
		return err
	}
	query := map[string]string{"uploadId": uploadID}
	rawURL := fmt.Sprintf("%s://%s%s?%s", scheme, host, objectPath, buildCanonicalQuery(query))
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, rawURL, nil)
	if err != nil {
		return err
	}
	req.Host = host
	c.signRequest(req, canonicalURI, query, nil, time.Now().UTC())

	resp, err := c.HTTPClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound || (resp.StatusCode >= 200 && resp.StatusCode < 300) {
		return nil
	}
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	return fmt.Errorf("OSS AbortMultipart HTTP %d: %s", resp.StatusCode, string(body))
}

func hmacSHA256(key []byte, data string) []byte {
	h := hmac.New(sha256.New, key)
	h.Write([]byte(data))
	return h.Sum(nil)
}

func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func ossURIEncode(s string, keepSlash bool) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		ch := s[i]
		if (ch >= 'A' && ch <= 'Z') || (ch >= 'a' && ch <= 'z') || (ch >= '0' && ch <= '9') ||
			ch == '-' || ch == '_' || ch == '.' || ch == '~' || (keepSlash && ch == '/') {
			b.WriteByte(ch)
		} else {
			fmt.Fprintf(&b, "%%%02X", ch)
		}
	}
	return b.String()
}

func buildCanonicalQuery(params map[string]string) string {
	if len(params) == 0 {
		return ""
	}
	keys := make([]string, 0, len(params))
	for k := range params {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		ek := ossURIEncode(k, false)
		v := params[k]
		if v == "" {
			parts = append(parts, ek)
		} else {
			parts = append(parts, ek+"="+ossURIEncode(v, false))
		}
	}
	return strings.Join(parts, "&")
}
