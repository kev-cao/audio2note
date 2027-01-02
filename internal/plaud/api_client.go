package plaud

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	defaultHost    = "https://api.plaud.ai"
	defaultTimeout = 60 * time.Second

	// listPath fetches the first page of the library. Subsequent pages are
	// fetched by appending &cursor=<next_cursor> from the prior response.
	listPath = "/file-app/v4/recordings/all?sort_by=created&sort_order=desc&page_size=25"

	// validatePath is a lightweight authenticated request used to verify the token.
	validatePath = "/user-app/profile/workspace/me?fields=state"

	// listDetailConcurrency bounds the per-recording detail fetches ListFiles
	// issues so a large library doesn't open one connection per recording.
	listDetailConcurrency = 8
)

type apiClient struct {
	token string
	host  string
	http  *http.Client
}

// NewClient builds a Client backed by the real Plaud API. It loads the bearer
// token from config.json and returns an error if the token is not present.
func NewClient() (Client, error) {
	token, err := LoadToken()
	if err != nil {
		return nil, fmt.Errorf("load plaud token: %w", err)
	}
	return NewClientWithToken(token), nil
}

// NewClientWithToken builds a Client for an explicit token, e.g. to check one
// before saving it.
func NewClientWithToken(token string) Client {
	host := defaultHost
	// Development only: point at a stand-in for the Plaud API.
	if h := os.Getenv("AUDIO2NOTE_PLAUD_URL"); h != "" {
		host = h
	}
	return newAPIClient(strings.TrimSpace(token), host)
}

// HTTPError is a non-2xx answer from the Plaud API.
type HTTPError struct {
	Method, Path string
	Status       int
	Body         string
}

func (e *HTTPError) Error() string {
	return fmt.Sprintf("plaud %s %s: http %d: %s", e.Method, e.Path, e.Status, e.Body)
}

// newAPIClient is unexported so tests can point the client at a httptest URL.
func newAPIClient(token, host string) *apiClient {
	return &apiClient{
		token: token,
		host:  host,
		http:  &http.Client{Timeout: defaultTimeout},
	}
}

// Validate checks the token with a lightweight workspace-profile request.
func (c *apiClient) Validate(ctx context.Context) error {
	var ignore struct{}
	return c.doAPI(ctx, "GET", validatePath, &ignore)
}

// ListFiles walks every page of the library and returns all recordings.
func (c *apiClient) ListFiles(ctx context.Context) ([]File, error) {
	var items []listItem
	cursor := ""
	for {
		page, next, err := c.fetchPage(ctx, cursor)
		if err != nil {
			return nil, err
		}
		items = append(items, page...)
		if next == "" {
			break
		}
		cursor = next
	}
	return c.WithDetails(ctx, toFiles(items))
}

// ListPage returns one page of recordings and the cursor for the next page.
func (c *apiClient) ListPage(ctx context.Context, cursor string) ([]File, string, error) {
	files, next, err := c.ListPageBasic(ctx, cursor)
	if err != nil {
		return nil, "", err
	}
	files, err = c.WithDetails(ctx, files)
	if err != nil {
		return nil, "", err
	}
	return files, next, nil
}

// ListPageBasic returns one page using only the list request.
func (c *apiClient) ListPageBasic(ctx context.Context, cursor string) ([]File, string, error) {
	items, next, err := c.fetchPage(ctx, cursor)
	if err != nil {
		return nil, "", err
	}
	return toFiles(items), next, nil
}

type listItem struct {
	FileID     string `json:"file_id"`
	Name       string `json:"name"`
	DurationMS int64  `json:"duration_ms"`
	CreatedMS  int64  `json:"created_at_show_ms"`
}

func toFiles(items []listItem) []File {
	files := make([]File, len(items))
	for i, it := range items {
		files[i] = File{
			ID:       ID(it.FileID),
			Filename: it.Name,
			Duration: time.Duration(it.DurationMS) * time.Millisecond,
		}
		if it.CreatedMS > 0 {
			files[i].CreatedAt = time.UnixMilli(it.CreatedMS)
		}
	}
	return files
}

// fetchPage GETs a single page of recordings starting at cursor ("" for the
// first page) and returns its items plus the cursor for the following page.
func (c *apiClient) fetchPage(ctx context.Context, cursor string) ([]listItem, string, error) {
	p := listPath
	if cursor != "" {
		p += "&cursor=" + url.QueryEscape(cursor)
	}
	var resp struct {
		Data struct {
			Items      []listItem `json:"items"`
			NextCursor string     `json:"next_cursor"`
		} `json:"data"`
	}
	if err := c.doAPI(ctx, "GET", p, &resp); err != nil {
		return nil, "", err
	}
	return resp.Data.Items, resp.Data.NextCursor, nil
}

// WithDetails returns a copy of files with the fields the list payload omits
// (HasTranscript and the audio extension), fetching each recording's detail
// concurrently. Fails if any detail fetch fails.
func (c *apiClient) WithDetails(ctx context.Context, in []File) ([]File, error) {
	files := append([]File(nil), in...)
	errs := make([]error, len(files))
	sem := make(chan struct{}, listDetailConcurrency)
	var wg sync.WaitGroup
	for i := range files {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			d, err := c.getDetail(ctx, files[i].ID)
			if err != nil {
				errs[i] = err
				return
			}
			files[i].Extension = d.extension
			files[i].HasTranscript = d.transcriptURL != ""
		}(i)
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			return nil, fmt.Errorf("plaud: file detail for %s: %w", files[i].ID, err)
		}
	}
	return files, nil
}

func (c *apiClient) DownloadRecording(
	ctx context.Context, id ID, outputFilePath string,
) (string, error) {
	d, err := c.getDetail(ctx, id)
	if err != nil {
		return "", err
	}
	if d.audioURL == "" {
		return "", fmt.Errorf("plaud: no audio for %s", id)
	}
	if err := c.downloadToFile(ctx, d.audioURL, outputFilePath); err != nil {
		return "", err
	}
	return filepath.Abs(outputFilePath)
}

func (c *apiClient) DownloadTranscript(
	ctx context.Context, id ID, outputFilePath string,
) (string, error) {
	d, err := c.getDetail(ctx, id)
	if err != nil {
		return "", err
	}
	if d.transcriptURL == "" {
		return "", fmt.Errorf("plaud: no transcript available for %s", id)
	}
	gzBody, err := c.fetchURL(ctx, d.transcriptURL)
	if err != nil {
		return "", err
	}
	plain, err := gunzip(gzBody)
	if err != nil {
		return "", fmt.Errorf("gunzip transcript %s: %w", id, err)
	}
	norm, err := normalizeTranscript(plain)
	if err != nil {
		return "", err
	}
	if err := os.WriteFile(outputFilePath, norm, 0o644); err != nil {
		return "", err
	}
	return filepath.Abs(outputFilePath)
}

func (c *apiClient) RenameFile(ctx context.Context, id ID, newName string) error {
	d, err := c.getDetail(ctx, id)
	if err != nil {
		return err
	}
	if d.nodeID == "" {
		return fmt.Errorf("plaud: no node id for %s", id)
	}
	// origin_version must match the node's current version_ms or the API
	// rejects the rename with a version conflict.
	body := map[string]any{
		"name":           newName,
		"origin_version": d.version,
	}
	var ignore struct{}
	return c.doAPIWithBody(ctx, "PATCH", "/file-app/v4/nodes/rename/"+d.nodeID, body, &ignore)
}

func (c *apiClient) TrashFiles(ctx context.Context, ids []ID) error {
	_, err := c.trashFiles(ctx, ids)
	return err
}

// trashFiles also returns the recordings Plaud no longer has.
func (c *apiClient) trashFiles(ctx context.Context, ids []ID) (missing []ID, err error) {
	var items []nodeRef
	for _, id := range ids {
		d, err := c.getDetail(ctx, id)
		var se *statusError
		if errors.As(err, &se) && se.status == statusNotFound {
			missing = append(missing, id)
			continue
		}
		if err != nil {
			return nil, err
		}
		if d.nodeID == "" {
			return nil, fmt.Errorf("plaud: no node id for %s", id)
		}
		items = append(items, nodeRef{d.nodeID, d.version})
	}
	if len(items) == 0 {
		return missing, nil
	}
	// Without the flag, the folder Plaud keeps each recording in stays behind, empty.
	return missing, c.changeNodes(ctx, "DELETE", "trash", map[string]any{"items": items, "enable_move_parent_to_trash": true}, true)
}

// DeleteFiles goes through the trash, the only place Plaud deletes from. The
// trash is read first so that recordings already in it, for instance because
// an earlier attempt stopped halfway, aren't mistaken for missing ones.
func (c *apiClient) DeleteFiles(ctx context.Context, ids []ID) ([]ID, error) {
	trash, err := c.ListTrash(ctx)
	if err != nil {
		return nil, err
	}
	notIn := func(trash []TrashItem, ids []ID) (out []ID) {
		for _, id := range ids {
			if !slices.ContainsFunc(trash, func(t TrashItem) bool { return t.has(id) }) {
				out = append(out, id)
			}
		}
		return out
	}
	var gone []ID
	if outside := notIn(trash, ids); len(outside) > 0 {
		if gone, err = c.trashFiles(ctx, outside); err != nil {
			return gone, err
		}
		// Anything just trashed has to show up, or it can't be called deleted.
		trashed := slices.DeleteFunc(outside, func(id ID) bool { return slices.Contains(gone, id) })
		for try := 0; len(trashed) > 0; try++ {
			if trash, err = c.ListTrash(ctx); err != nil {
				return gone, err
			}
			if len(notIn(trash, trashed)) == 0 {
				break
			}
			if try == 4 {
				return gone, errors.New("plaud: a recording was moved to the trash but isn't listed there")
			}
			select {
			case <-ctx.Done():
				return gone, ctx.Err()
			case <-time.After(trashPoll):
			}
		}
	}
	var errs []error
	for _, t := range trash {
		var mine []ID
		for _, f := range t.Files {
			if slices.Contains(ids, f.ID) {
				mine = append(mine, f.ID)
			}
		}
		if len(mine) == 0 {
			continue
		}
		if len(mine) < len(t.Files) {
			errs = append(errs, fmt.Errorf("plaud: %s is in a trashed folder with other recordings", mine[0]))
			continue
		}
		if err := c.DeleteTrash(ctx, t); err != nil {
			errs = append(errs, err)
			continue
		}
		gone = append(gone, mine...)
	}
	return gone, errors.Join(errs...)
}

func (t TrashItem) has(id ID) bool {
	return slices.ContainsFunc(t.Files, func(f File) bool { return f.ID == id })
}

// trashPoll is the wait between looks for a recording that was just trashed.
var trashPoll = time.Second

func (c *apiClient) RestoreTrash(ctx context.Context, item TrashItem) error {
	return c.changeNodes(ctx, "POST", "restore", map[string]any{"items": []nodeRef{{item.NodeID, item.Version}}}, false)
}

func (c *apiClient) DeleteTrash(ctx context.Context, item TrashItem) error {
	return c.changeNodes(ctx, "DELETE", "delete", map[string]any{"items": []nodeRef{{item.NodeID, item.Version}}}, true)
}

// nodeRef names a file or folder; see RenameFile about the version.
type nodeRef struct {
	NodeID        string `json:"node_id"`
	OriginVersion int64  `json:"origin_version"`
}

// changeNodes trashes, restores or deletes nodes. Plaud reports success even
// when items fail, and lists those instead. missingOK ignores the ones that
// don't exist.
func (c *apiClient) changeNodes(ctx context.Context, method, action string, body any, missingOK bool) error {
	var resp struct {
		Data struct {
			Failed []struct {
				NodeID  string `json:"node_id"`
				Code    string `json:"error_code"`
				Message string `json:"error_message"`
			} `json:"failed"`
		} `json:"data"`
	}
	if err := c.doAPIWithBody(ctx, method, "/file-app/v4/nodes/"+action, body, &resp); err != nil {
		return err
	}
	for _, f := range resp.Data.Failed {
		if !missingOK || f.Code != strconv.Itoa(statusNotFound) {
			return fmt.Errorf("plaud: %s %s: %s (%s)", action, f.NodeID, f.Message, f.Code)
		}
	}
	return nil
}

func (c *apiClient) ListTrash(ctx context.Context) ([]TrashItem, error) {
	nodes, err := c.trashContent(ctx, "")
	if err != nil {
		return nil, err
	}
	items := make([]TrashItem, len(nodes))
	errs := make([]error, len(nodes))
	sem := make(chan struct{}, listDetailConcurrency)
	var wg sync.WaitGroup
	for i, n := range nodes {
		wg.Go(func() {
			sem <- struct{}{}
			defer func() { <-sem }()
			var files []File
			files, errs[i] = c.trashedFiles(ctx, n, 0)
			items[i] = TrashItem{NodeID: n.NodeID, Version: n.VersionMS, Name: n.Name, TrashedAt: time.UnixMilli(n.TrashedMS), Files: files}
		})
	}
	wg.Wait()
	if err := errors.Join(errs...); err != nil {
		return nil, err
	}
	slices.SortStableFunc(items, func(a, b TrashItem) int { return b.TrashedAt.Compare(a.TrashedAt) })
	return items, nil
}

type trashNode struct {
	NodeID     string `json:"node_id"`
	FileID     string `json:"file_id"` // empty for folders
	Name       string `json:"name"`
	DurationMS int64  `json:"duration_ms"`
	CreatedMS  int64  `json:"created_at_show_ms"`
	TrashedMS  int64  `json:"trashed_at_ms"`
	VersionMS  int64  `json:"version_ms"`
}

// trashedFiles returns the recordings in n, looking through nested folders.
func (c *apiClient) trashedFiles(ctx context.Context, n trashNode, depth int) ([]File, error) {
	if n.FileID != "" {
		return []File{{ID: ID(n.FileID), Filename: n.Name, Duration: time.Duration(n.DurationMS) * time.Millisecond, CreatedAt: time.UnixMilli(n.CreatedMS)}}, nil
	}
	if depth > 20 {
		return nil, fmt.Errorf("plaud: folders in trash are nested too deeply")
	}
	nodes, err := c.trashContent(ctx, n.NodeID)
	if err != nil {
		return nil, err
	}
	var files []File
	for _, child := range nodes {
		inner, err := c.trashedFiles(ctx, child, depth+1)
		if err != nil {
			return nil, err
		}
		files = append(files, inner...)
	}
	return files, nil
}

// trashContent lists the trash itself, or a folder in it.
func (c *apiClient) trashContent(ctx context.Context, folder string) ([]trashNode, error) {
	var out []trashNode
	for cursor := ""; ; {
		q := url.Values{"scope": {"trash"}, "page_size": {"100"}}
		if folder != "" {
			q.Set("node_id", folder)
		}
		if cursor != "" {
			q.Set("cursor", cursor)
		}
		var resp struct {
			Data struct {
				Items []trashNode `json:"items"`
				Next  string      `json:"next_cursor"`
			} `json:"data"`
		}
		if err := c.doAPI(ctx, "GET", "/file-app/v4/folders/content?"+q.Encode(), &resp); err != nil {
			return nil, err
		}
		out = append(out, resp.Data.Items...)
		if resp.Data.Next == "" || resp.Data.Next == cursor {
			return out, nil
		}
		cursor = resp.Data.Next
	}
}

func (c *apiClient) GetHighlights(ctx context.Context, id ID) ([]Highlight, error) {
	d, err := c.getDetail(ctx, id)
	if err != nil {
		return nil, err
	}
	if d.highlightsURL == "" {
		return nil, nil
	}
	body, err := c.fetchURL(ctx, d.highlightsURL)
	if err != nil {
		return nil, err
	}
	var raw []struct {
		Timestamp int64 `json:"timestamp"`
	}
	if err := json.Unmarshal(body, &raw); err != nil {
		return nil, fmt.Errorf("parse highlights: %w", err)
	}
	out := make([]Highlight, len(raw))
	for i, r := range raw {
		out[i] = Highlight(time.Duration(r.Timestamp) * time.Millisecond)
	}
	return out, nil
}

// recordingDetail is the subset of /file-app/v4/files/detail we consume. The
// content URLs are freshly-signed on each fetch and expire, so detail is
// re-fetched per operation rather than cached.
type recordingDetail struct {
	nodeID        string
	version       int64
	extension     string
	audioURL      string
	transcriptURL string
	highlightsURL string
}

func (c *apiClient) getDetail(ctx context.Context, id ID) (recordingDetail, error) {
	var resp struct {
		Data struct {
			Node struct {
				NodeID    string `json:"node_id"`
				VersionMS int64  `json:"version_ms"`
			} `json:"node"`
			Objects []struct {
				ObjectType string `json:"object_type"`
				ContentURL string `json:"content_url"`
				MimeType   string `json:"mime_type"`
			} `json:"objects"`
		} `json:"data"`
	}
	if err := c.doAPI(ctx, "GET", "/file-app/v4/files/detail/"+string(id), &resp); err != nil {
		return recordingDetail{}, err
	}
	d := recordingDetail{
		nodeID:  resp.Data.Node.NodeID,
		version: resp.Data.Node.VersionMS,
	}
	for _, o := range resp.Data.Objects {
		switch o.ObjectType {
		case "AUDIO":
			d.audioURL = o.ContentURL
			d.extension = extensionFor(o.ContentURL, o.MimeType)
		case "TRANSCRIPT":
			d.transcriptURL = o.ContentURL
		case "MARK_MEMO":
			// The user-marked highlights. POLISHED_TRANSCRIPT, OUTLINE, and
			// SUMMARY objects also appear here but aren't consumed.
			d.highlightsURL = o.ContentURL
		}
	}
	return d, nil
}

// normalizeTranscript rewrites Plaud's transcript segments into the shape the
// MacWhisper speaker editor and summarizer expect: a JSON array of segments
// whose spoken text lives under "text" (Plaud names it "content"). Every other
// field (speaker, start/end times) is preserved.
func normalizeTranscript(plain []byte) ([]byte, error) {
	var segs []map[string]json.RawMessage
	if err := json.Unmarshal(plain, &segs); err != nil {
		return nil, fmt.Errorf("parse plaud transcript: %w", err)
	}
	for _, seg := range segs {
		if _, ok := seg["text"]; ok {
			continue
		}
		if content, ok := seg["content"]; ok {
			seg["text"] = content
			delete(seg, "content")
		}
	}
	return json.Marshal(segs)
}

// extensionFor derives the audio file extension from the storage URL (its path
// ends in e.g. ".ogg"), falling back to the MIME type.
func extensionFor(contentURL, mime string) string {
	if u, _, _ := strings.Cut(contentURL, "?"); u != "" {
		if ext := path.Ext(u); ext != "" {
			return ext
		}
	}
	switch mime {
	case "audio/ogg":
		return ".ogg"
	case "audio/mpeg":
		return ".mp3"
	default:
		return ""
	}
}

// statusNotFound is Plaud's code for a recording that doesn't exist.
const statusNotFound = -1800311

// statusTokenExpired is Plaud's code for an expired token, sent as a 200.
const statusTokenExpired = -419

// statusError is a failure Plaud reports inside a 200 response.
type statusError struct {
	method, path string
	status       int
	msg          string
}

func (e *statusError) Error() string {
	return fmt.Sprintf("plaud %s %s: status=%d msg=%q", e.method, e.path, e.status, e.msg)
}

// doAPI sends an authenticated request to the Plaud API and decodes the JSON
// response into dst. Errors on non-2xx HTTP or non-zero `status` in the
// response envelope.
func (c *apiClient) doAPI(ctx context.Context, method, path string, dst any) error {
	return c.doAPIWithBody(ctx, method, path, nil, dst)
}

// doAPIWithBody is doAPI plus a JSON request body. nil body skips the body
// (GETs use this).
func (c *apiClient) doAPIWithBody(
	ctx context.Context, method, path string, body any, dst any,
) error {
	var reqBody io.Reader
	if body != nil {
		buf, err := json.Marshal(body)
		if err != nil {
			return fmt.Errorf("plaud %s %s: marshal body: %w", method, path, err)
		}
		reqBody = bytes.NewReader(buf)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.host+path, reqBody)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "bearer "+c.token)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	respBody, err := io.ReadAll(resp.Body)
	if err != nil {
		return err
	}
	if resp.StatusCode/100 != 2 {
		return &HTTPError{Method: method, Path: path, Status: resp.StatusCode, Body: string(respBody)}
	}
	var envelope struct {
		Status int    `json:"status"`
		Msg    string `json:"msg"`
	}
	if err := json.Unmarshal(respBody, &envelope); err == nil && envelope.Status != 0 {
		if envelope.Status == statusTokenExpired {
			return &HTTPError{Method: method, Path: path, Status: http.StatusUnauthorized, Body: envelope.Msg}
		}
		return &statusError{method, path, envelope.Status, envelope.Msg}
	}
	return json.Unmarshal(respBody, dst)
}

// fetchURL GETs a presigned URL (no auth header) and returns the full body.
func (c *apiClient) fetchURL(ctx context.Context, url string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", url, nil)
	if err != nil {
		return nil, err
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return nil, fmt.Errorf("download %s: http %d", url, resp.StatusCode)
	}
	return io.ReadAll(resp.Body)
}

// downloadToFile streams a presigned URL body to dest. No auth header — the
// presigned URL carries its own credentials in the query string.
func (c *apiClient) downloadToFile(ctx context.Context, url, dest string) error {
	req, err := http.NewRequestWithContext(ctx, "GET", url, nil)
	if err != nil {
		return err
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("download %s: http %d", url, resp.StatusCode)
	}
	f, err := os.Create(dest)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = io.Copy(f, resp.Body)
	return err
}

func gunzip(b []byte) ([]byte, error) {
	gz, err := gzip.NewReader(bytes.NewReader(b))
	if err != nil {
		return nil, err
	}
	defer gz.Close()
	return io.ReadAll(gz)
}
