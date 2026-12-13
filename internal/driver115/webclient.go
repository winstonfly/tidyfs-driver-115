package driver115

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/winstonfly/tidyfs-driver-115/internal/tsp"
)

const webAPIBase = "https://webapi.115.com"

// webClient operates 115 Cloud via QR-scanned or pasted Cookie session (webapi.115.com)
// and persists rotated Set-Cookie values back to the session file automatically.
type webClient struct {
	mu          sync.Mutex
	cookie      string
	sessionPath string
	rootCID     string
	maxPages    int
	maxDepth    int // 1 = current dir only (default), 0 = unlimited recursion
	http        *http.Client
	limiter     *rateLimiter
}

func newWebClient(cookie, rootCID, sessionPath string, qps float64) *webClient {
	if rootCID == "" {
		rootCID = "0"
	}
	return &webClient{
		cookie:      cookie,
		sessionPath: sessionPath,
		rootCID:     rootCID,
		http:        &http.Client{Timeout: 45 * time.Second},
		limiter:     newRateLimiter(qps),
	}
}

func (w *webClient) normCID(id string) string {
	if id == "" || id == "/" {
		return w.rootCID
	}
	return id
}

func (w *webClient) do(method, rawURL string, form url.Values) ([]byte, error) {
	var lastErr error
	for attempt := 0; attempt <= 4; attempt++ {
		w.limiter.Wait()

		var body io.Reader
		if method == http.MethodPost && form != nil {
			body = strings.NewReader(form.Encode())
		}
		req, err := http.NewRequest(method, rawURL, body)
		if err != nil {
			return nil, err
		}
		w.mu.Lock()
		curCookie := w.cookie
		w.mu.Unlock()
		req.Header.Set("Cookie", curCookie)
		req.Header.Set("User-Agent", defaultUserAgent)
		req.Header.Set("Referer", "https://115.com/")
		req.Header.Set("Accept", "application/json")
		if method == http.MethodPost {
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		}

		resp, err := w.http.Do(req)
		if err != nil {
			lastErr = err
			time.Sleep(time.Duration(600*(1<<attempt)) * time.Millisecond)
			continue
		}
		w.mergeSetCookies(resp.Cookies())
		raw, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()

		if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500 {
			lastErr = fmt.Errorf("115 webapi transient HTTP %d", resp.StatusCode)
			time.Sleep(time.Duration(800*(1<<attempt)) * time.Millisecond)
			continue
		}
		if resp.StatusCode >= 400 {
			return nil, fmt.Errorf("115 webapi HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
		}
		return raw, nil
	}
	return nil, lastErr
}

// mergeSetCookies captures rotated 115 auth cookies (UID/CID/SEID/KID) from
// responses and persists them back to the session file for seamless keep-alive.
func (w *webClient) mergeSetCookies(incoming []*http.Cookie) {
	if len(incoming) == 0 {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()

	kv := make(map[string]string)
	var order []string
	for _, part := range strings.Split(w.cookie, ";") {
		part = strings.TrimSpace(part)
		if idx := strings.IndexByte(part, '='); idx > 0 {
			k := strings.TrimSpace(part[:idx])
			v := strings.TrimSpace(part[idx+1:])
			if _, seen := kv[k]; !seen {
				order = append(order, k)
			}
			kv[k] = v
		}
	}

	changed := false
	for _, c := range incoming {
		k := strings.TrimSpace(c.Name)
		v := strings.TrimSpace(c.Value)
		if k == "" || v == "" || v == "deleted" {
			continue
		}
		if k != "UID" && k != "CID" && k != "SEID" && k != "KID" {
			continue
		}
		if kv[k] != v {
			if _, seen := kv[k]; !seen {
				order = append(order, k)
			}
			kv[k] = v
			changed = true
		}
	}
	if !changed {
		return
	}

	var pairs []string
	for _, k := range order {
		pairs = append(pairs, k+"="+kv[k])
	}
	w.cookie = strings.Join(pairs, "; ")

	if w.sessionPath != "" {
		if sess, err := LoadSession(w.sessionPath); err == nil {
			sess.Cookie = w.cookie
			_ = SaveSession(w.sessionPath, sess)
		}
	}
}

// CheckCookieAuth validates a 115 cookie string against my.115.com.
func CheckCookieAuth(cookie string) (string, error) {
	return newWebClient(cookie, "0", "", 1.5).CheckAuth()
}

func (w *webClient) CheckAuth() (string, error) {
	raw, err := w.do(http.MethodGet, "https://my.115.com/?ct=ajax&ac=nav", nil)
	if err != nil {
		return "", err
	}
	var res struct {
		State bool `json:"state"`
		Data  struct {
			UserID   json.RawMessage `json:"user_id"`
			UserName string          `json:"user_name"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &res); err != nil || !res.State {
		return "", fmt.Errorf("115 session expired or invalid; please re-run: tidyfs-driver-115 login")
	}
	uid := strings.Trim(string(res.Data.UserID), `"`)
	return fmt.Sprintf("%s (uid=%s)", res.Data.UserName, uid), nil
}

func (w *webClient) List(ignoreTrash bool) ([]tsp.FileNode, error) {
	var out []tsp.FileNode
	pagesFetched := 0
	maxPages := w.maxPages
	if maxPages <= 0 {
		maxPages = 50
	}

	var walk func(cid, relDir string, depth int) error
	walk = func(cid, relDir string, depth int) error {
		offset := 0
		const limit = 200
		for {
			pagesFetched++
			if pagesFetched > maxPages {
				return fmt.Errorf("安全护栏已熔断：单次扫描已超过 %d 页（约 %d 个条目），为防 115 风控已自动停止。请改用更细的子目录 CID，或在 config.yaml 调大 max_list_pages", maxPages, maxPages*limit)
			}
			q := url.Values{}
			q.Set("aid", "1")
			q.Set("cid", cid)
			q.Set("o", "user_ptime")
			q.Set("asc", "0")
			q.Set("offset", strconv.Itoa(offset))
			q.Set("limit", strconv.Itoa(limit))
			q.Set("show_dir", "1")
			q.Set("format", "json")

			raw, err := w.do(http.MethodGet, webAPIBase+"/files?"+q.Encode(), nil)
			if err != nil {
				return err
			}
			var resp struct {
				State bool            `json:"state"`
				ErrNo json.RawMessage `json:"errNo"`
				Error string          `json:"error"`
				Count int             `json:"count"`
				Data  []raw115WebItem `json:"data"`
			}
			if err := json.Unmarshal(raw, &resp); err != nil {
				return fmt.Errorf("decode 115 files list: %w", err)
			}
			if !resp.State {
				return fmt.Errorf("115 files list error (%d): %s", rawToInt(resp.ErrNo), resp.Error)
			}

			for _, it := range resp.Data {
				if it.Name == "" {
					continue
				}
				fid := rawToString(it.FID)
				itemCID := rawToString(it.CID)
				// Directory has cid != "" and fid == ""
				isDir := fid == ""
				if ignoreTrash && isDir && it.Name == TrashDirName {
					continue
				}
				nodeID := fid
				if isDir {
					nodeID = itemCID
				}
				relPath := path.Clean("/" + path.Join(relDir, it.Name))
				parent := cid
				if cid == w.rootCID {
					parent = "/"
				}
				modTime := time.Now().UTC().Format(time.RFC3339)
				if ts := rawToInt(it.Time); ts > 0 {
					modTime = time.Unix(ts, 0).UTC().Format(time.RFC3339)
				}
				out = append(out, tsp.FileNode{
					NodeID:   nodeID,
					ParentID: parent,
					RelPath:  relPath,
					Name:     it.Name,
					Size:     rawToInt(it.Size),
					SHA1:     strings.ToLower(it.SHA1),
					IsDir:    isDir,
					ModTime:  modTime,
				})
				if isDir && nodeID != "" && (w.maxDepth == 0 || depth < w.maxDepth) {
					if err := walk(nodeID, relPath, depth+1); err != nil {
						return err
					}
				}
			}

			if len(resp.Data) < limit || offset+len(resp.Data) >= resp.Count {
				break
			}
			offset += limit
		}
		return nil
	}
	if err := walk(w.rootCID, "/", 1); err != nil {
		return nil, err
	}
	return out, nil
}

func rawToInt(raw json.RawMessage) int64 {
	s := strings.Trim(strings.TrimSpace(string(raw)), `"`)
	if s == "" || s == "null" {
		return 0
	}
	v, _ := strconv.ParseInt(s, 10, 64)
	return v
}

func rawToString(raw json.RawMessage) string {
	s := strings.TrimSpace(string(raw))
	if s == "" || s == "null" {
		return ""
	}
	return strings.Trim(s, `"`)
}

type raw115WebItem struct {
	FID  json.RawMessage `json:"fid"`
	CID  json.RawMessage `json:"cid"`
	Name string          `json:"n"`
	Size json.RawMessage `json:"s"`
	SHA1 string          `json:"sha"`
	Time json.RawMessage `json:"te"`
}

func (w *webClient) Mkdir(parentID, name string) (string, bool, error) {
	form := url.Values{}
	form.Set("pid", w.normCID(parentID))
	form.Set("cname", name)
	raw, err := w.do(http.MethodPost, webAPIBase+"/files/add", form)
	if err != nil {
		return "", false, err
	}
	var resp struct {
		State bool            `json:"state"`
		ErrNo json.RawMessage `json:"errno"`
		Error string          `json:"error"`
		CID   json.RawMessage `json:"cid"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		return "", false, err
	}
	if resp.State {
		return rawToString(resp.CID), false, nil
	}
	// errno 20004 = folder already exists
	if rawToInt(resp.ErrNo) == 20004 {
		// Look up existing child dir ID
		nodes, listErr := w.listSingleLevel(w.normCID(parentID))
		if listErr == nil {
			for _, n := range nodes {
				if n.IsDir && n.Name == name {
					return n.NodeID, true, nil
				}
			}
		}
		return "", true, fmt.Errorf("folder %q already exists but could not resolve cid", name)
	}
	return "", false, fmt.Errorf("115 mkdir error (%d): %s", rawToInt(resp.ErrNo), resp.Error)
}

func (w *webClient) listSingleLevel(cid string) ([]tsp.FileNode, error) {
	q := url.Values{}
	q.Set("aid", "1")
	q.Set("cid", cid)
	q.Set("limit", "200")
	q.Set("show_dir", "1")
	q.Set("format", "json")
	raw, err := w.do(http.MethodGet, webAPIBase+"/files?"+q.Encode(), nil)
	if err != nil {
		return nil, err
	}
	var resp struct {
		State bool            `json:"state"`
		Data  []raw115WebItem `json:"data"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		return nil, err
	}
	var out []tsp.FileNode
	for _, it := range resp.Data {
		fid := rawToString(it.FID)
		itemCID := rawToString(it.CID)
		isDir := fid == ""
		id := fid
		if isDir {
			id = itemCID
		}
		out = append(out, tsp.FileNode{NodeID: id, Name: it.Name, IsDir: isDir})
	}
	return out, nil
}

func (w *webClient) Move(nodeID, dstParentID, newName string) (string, error) {
	if err := w.BatchMove([]string{nodeID}, dstParentID); err != nil {
		return "", err
	}
	if newName != "" {
		if _, err := w.Rename(nodeID, newName); err != nil {
			return "", err
		}
	}
	return nodeID, nil
}

func is115BusyErr(msg string) bool {
	return strings.Contains(msg, "尚未执行完成") ||
		strings.Contains(msg, "请稍后再试") ||
		strings.Contains(msg, "正在操作") ||
		strings.Contains(msg, "稍后")
}

func (w *webClient) BatchMove(nodeIDs []string, dstParentID string) error {
	pid := w.normCID(dstParentID)
	for i := 0; i < len(nodeIDs); i += 100 {
		end := i + 100
		if end > len(nodeIDs) {
			end = len(nodeIDs)
		}
		form := url.Values{}
		form.Set("pid", pid)
		for idx, id := range nodeIDs[i:end] {
			form.Set(fmt.Sprintf("fid[%d]", idx), id)
		}
		var lastErr error
		for attempt := 0; attempt <= 5; attempt++ {
			raw, err := w.do(http.MethodPost, webAPIBase+"/files/move", form)
			if err != nil {
				return err
			}
			var resp struct {
				State bool   `json:"state"`
				Error string `json:"error"`
			}
			if err := json.Unmarshal(raw, &resp); err == nil && !resp.State {
				lastErr = fmt.Errorf("115 move error: %s", resp.Error)
				if is115BusyErr(resp.Error) && attempt < 5 {
					time.Sleep(time.Duration(2*(attempt+1)) * time.Second)
					continue
				}
				return lastErr
			}
			lastErr = nil
			break
		}
		if lastErr != nil {
			return lastErr
		}
	}
	return nil
}

func (w *webClient) Rename(nodeID, newName string) (string, error) {
	form := url.Values{}
	form.Set(fmt.Sprintf("files_new_name[%s]", nodeID), newName)
	for attempt := 0; attempt <= 5; attempt++ {
		raw, err := w.do(http.MethodPost, webAPIBase+"/files/batch_rename", form)
		if err != nil {
			return "", err
		}
		var resp struct {
			State bool   `json:"state"`
			Error string `json:"error"`
		}
		if err := json.Unmarshal(raw, &resp); err == nil && !resp.State {
			if is115BusyErr(resp.Error) && attempt < 5 {
				time.Sleep(time.Duration(2*(attempt+1)) * time.Second)
				continue
			}
			return "", fmt.Errorf("115 rename error: %s", resp.Error)
		}
		return nodeID, nil
	}
	return "", fmt.Errorf("115 rename timed out waiting for upstream lock")
}

func (w *webClient) Remove(nodeID string) error {
	form := url.Values{}
	form.Set("fid[0]", nodeID)
	form.Set("ignore_warn", "1")
	raw, err := w.do(http.MethodPost, webAPIBase+"/rb/delete", form)
	if err != nil {
		return err
	}
	var resp struct {
		State bool   `json:"state"`
		Error string `json:"error"`
	}
	if err := json.Unmarshal(raw, &resp); err == nil && !resp.State {
		return fmt.Errorf("115 delete error: %s", resp.Error)
	}
	return nil
}

func (w *webClient) Exists(nodeID string) (bool, error) {
	q := url.Values{}
	q.Set("file_id", nodeID)
	raw, err := w.do(http.MethodGet, webAPIBase+"/files/get_info?"+q.Encode(), nil)
	if err != nil {
		return false, nil
	}
	var resp struct {
		State bool `json:"state"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		return false, nil
	}
	return resp.State, nil
}
