package driver115

import (
	"bytes"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/winstonfly/tidyfs-driver-115/internal/tsp"
)

const (
	Version        = "0.1.0"
	DefaultBaseURL = "https://proapi.115.com/open"
	TrashDirName   = ".tidyfs_trash"
)

type rateLimiter struct {
	mu          sync.Mutex
	minInterval time.Duration
	nextAllowed time.Time
}

func newRateLimiter(qps float64) *rateLimiter {
	if qps <= 0 {
		qps = 1.5
	}
	return &rateLimiter{
		minInterval: time.Duration(float64(time.Second) / qps),
	}
}

func (r *rateLimiter) Wait() {
	r.mu.Lock()
	now := time.Now()
	if r.nextAllowed.After(now) {
		wait := r.nextAllowed.Sub(now)
		r.nextAllowed = r.nextAllowed.Add(r.minInterval)
		r.mu.Unlock()
		time.Sleep(wait)
		return
	}
	r.nextAllowed = now.Add(r.minInterval)
	r.mu.Unlock()
}

// Driver implements tsp.Driver for 115 Cloud OpenAPI, with an optional
// local ID-based mock backend (cfg["mock_root"]) for offline testing.
type Driver struct {
	token         string
	rootCID       string
	baseURL       string
	allowRootScan bool
	maxListPages  int
	maxDepth      int // Default 1 (current folder only, 0.5s & anti-risk); 0 = unlimited recursion
	http          *http.Client
	limiter       *rateLimiter
	web           *webClient
	mock          *mockIDStore
}

func New() *Driver {
	return &Driver{
		http: &http.Client{Timeout: 45 * time.Second},
	}
}

func stringVal(m map[string]any, key, fallback string) string {
	if v, ok := m[key]; ok && v != nil {
		if s, ok := v.(string); ok && strings.TrimSpace(s) != "" {
			return strings.TrimSpace(s)
		}
	}
	return fallback
}

func floatVal(m map[string]any, key string, fallback float64) float64 {
	if v, ok := m[key]; ok && v != nil {
		if f, ok := v.(float64); ok && f > 0 {
			return f
		}
	}
	return fallback
}

func boolVal(m map[string]any, key string, fallback bool) bool {
	if v, ok := m[key]; ok && v != nil {
		if b, ok := v.(bool); ok {
			return b
		}
	}
	return fallback
}

func intVal(m map[string]any, key string, fallback int) int {
	if v, ok := m[key]; ok && v != nil {
		if f, ok := v.(float64); ok && f > 0 {
			return int(f)
		}
	}
	return fallback
}

func (d *Driver) Handshake(cfg map[string]any) (tsp.HandshakeResult, error) {
	if mockRoot := stringVal(cfg, "mock_root", ""); mockRoot != "" {
		m, err := newMockIDStore(mockRoot)
		if err != nil {
			return tsp.HandshakeResult{}, err
		}
		d.mock = m
		return tsp.HandshakeResult{
			ProtocolVersion: "1.0",
			Name:            "tidyfs-driver-115 (mock)",
			Version:         Version,
			StoreID:         "115-mock:" + mockRoot,
			Root:            "115://mock",
			Capabilities: tsp.Capabilities{
				IDBased:        true,
				BatchMove:      true,
				InstantUpload:  true,
				ServerSideMove: true,
			},
		}, nil
	}

	d.rootCID = stringVal(cfg, "root_cid", "0")
	d.allowRootScan = boolVal(cfg, "allow_root_scan", false)
	d.maxListPages = intVal(cfg, "max_list_pages", 50)
	// Default max_depth=1 for instant 1-request listing (pass max_depth=0 for deep recursion)
	d.maxDepth = 1
	if v, ok := cfg["max_depth"]; ok && v != nil {
		if f, ok := v.(float64); ok && f >= 0 {
			d.maxDepth = int(f)
		}
	}
	qps := floatVal(cfg, "qps", 1.5)
	// Safety guardrail: clamp QPS <= 2.0 unless unsafe_qps is explicitly enabled
	if qps > 2.0 && !boolVal(cfg, "unsafe_qps", false) {
		fmt.Fprintf(os.Stderr, "[tidyfs-driver-115] 安全护栏: qps=%.1f 过高，已自动钳制为 2.0 防风控\n", qps)
		qps = 2.0
	}

	// Priority 1: Official 115 OpenAPI Bearer token
	d.token = stringVal(cfg, "token", os.Getenv("TIDYFS_115_TOKEN"))
	if d.token != "" {
		d.baseURL = strings.TrimRight(stringVal(cfg, "base_url", DefaultBaseURL), "/")
		d.limiter = newRateLimiter(qps)
		return tsp.HandshakeResult{
			ProtocolVersion: "1.0",
			Name:            "tidyfs-driver-115 (openapi)",
			Version:         Version,
			StoreID:         "115:" + d.rootCID,
			Root:            "115://" + d.rootCID,
			Capabilities: tsp.Capabilities{
				IDBased:        true,
				BatchMove:      true,
				InstantUpload:  true,
				ServerSideMove: true,
			},
		}, nil
	}

	// Priority 2: Explicit cookie or saved QR-login session (~/.tidyfs/115-session.json)
	cookie := stringVal(cfg, "cookie", os.Getenv("TIDYFS_115_COOKIE"))
	sessPath := stringVal(cfg, "session_path", "")
	if cookie == "" {
		if sessPath == "" {
			sessPath, _ = DefaultSessionPath()
		}
		if sess, err := LoadSession(sessPath); err == nil {
			cookie = sess.Cookie
		}
	}
	if cookie == "" {
		return tsp.HandshakeResult{}, fmt.Errorf("not logged in to 115: run `tidyfs-driver-115 login` to scan QR code, or provide config.cookie / config.token")
	}

	d.web = newWebClient(cookie, d.rootCID, sessPath, qps)
	d.web.maxPages = d.maxListPages
	d.web.maxDepth = d.maxDepth
	return tsp.HandshakeResult{
		ProtocolVersion: "1.0",
		Name:            "tidyfs-driver-115 (qr-session)",
		Version:         Version,
		StoreID:         "115:" + d.rootCID,
		Root:            "115://" + d.rootCID,
		Capabilities: tsp.Capabilities{
			IDBased:        true,
			BatchMove:      true,
			InstantUpload:  false,
			ServerSideMove: true,
		},
	}, nil
}

func (d *Driver) normCID(id string) string {
	if id == "" || id == "/" {
		return d.rootCID
	}
	return id
}

func (d *Driver) apiCall(method, endpoint string, params map[string]string, out any) error {
	var lastErr error
	for attempt := 0; attempt <= 4; attempt++ {
		d.limiter.Wait()

		reqURL := d.baseURL + endpoint
		var bodyReader io.Reader
		if method == http.MethodGet && len(params) > 0 {
			q := url.Values{}
			for k, v := range params {
				q.Set(k, v)
			}
			reqURL += "?" + q.Encode()
		} else if method == http.MethodPost && len(params) > 0 {
			form := url.Values{}
			for k, v := range params {
				form.Set(k, v)
			}
			bodyReader = strings.NewReader(form.Encode())
		}

		req, err := http.NewRequest(method, reqURL, bodyReader)
		if err != nil {
			return err
		}
		req.Header.Set("Authorization", "Bearer "+d.token)
		req.Header.Set("Accept", "application/json")
		if method == http.MethodPost {
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		}

		resp, err := d.http.Do(req)
		if err != nil {
			lastErr = err
			time.Sleep(time.Duration(600*(1<<attempt)) * time.Millisecond)
			continue
		}
		raw, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()

		if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500 {
			lastErr = fmt.Errorf("115 transient HTTP %d", resp.StatusCode)
			time.Sleep(time.Duration(800*(1<<attempt)) * time.Millisecond)
			continue
		}
		if resp.StatusCode >= 400 {
			return fmt.Errorf("115 HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
		}

		var env struct {
			State   *bool           `json:"state"`
			Code    int             `json:"code"`
			Message string          `json:"message"`
			Data    json.RawMessage `json:"data"`
		}
		if err := json.Unmarshal(raw, &env); err != nil {
			return fmt.Errorf("decode 115 response: %w", err)
		}
		if env.State != nil && !*env.State {
			return fmt.Errorf("115 API error (%d): %s", env.Code, env.Message)
		}
		if out != nil && len(env.Data) > 0 {
			if err := json.Unmarshal(env.Data, out); err != nil {
				return fmt.Errorf("decode 115 data: %w", err)
			}
		}
		return nil
	}
	return lastErr
}

func (d *Driver) List(computeSHA1, ignoreTrash bool) ([]tsp.FileNode, error) {
	if d.mock != nil {
		return d.mock.List(ignoreTrash)
	}
	if d.rootCID == "0" && !d.allowRootScan {
		return nil, fmt.Errorf("安全护栏已拦截：禁止对 115 根目录 (cid=0) 全盘递归扫描以防风控。请改用具体子目录别名（如 my115_inbox: / my115_movies:），或在 config.yaml 中显式设置 allow_root_scan: true")
	}
	if d.web != nil {
		return d.web.List(ignoreTrash)
	}
	var out []tsp.FileNode
	var walk func(cid, relDir string) error
	walk = func(cid, relDir string) error {
		offset := 0
		const limit = 200
		for {
			var items []struct {
				FID  string `json:"fid"`
				CID  string `json:"cid"`
				FN   string `json:"fn"`
				FS   int64  `json:"fs"`
				SHA1 string `json:"sha1"`
				FC   string `json:"fc"`
				UPT  int64  `json:"upt"`
			}
			err := d.apiCall(http.MethodGet, "/ufile/files", map[string]string{
				"cid":      cid,
				"limit":    strconv.Itoa(limit),
				"offset":   strconv.Itoa(offset),
				"show_dir": "1",
			}, &items)
			if err != nil {
				return err
			}
			for _, it := range items {
				if it.FN == "" {
					continue
				}
				isDir := it.FC == "0" || (it.FID == "" && it.CID != "")
				if ignoreTrash && isDir && it.FN == TrashDirName {
					continue
				}
				nodeID := it.FID
				if nodeID == "" {
					nodeID = it.CID
				}
				relPath := path.Clean("/" + path.Join(relDir, it.FN))
				parent := cid
				if cid == d.rootCID {
					parent = "/"
				}
				modTime := time.Now().UTC().Format(time.RFC3339)
				if it.UPT > 0 {
					modTime = time.Unix(it.UPT, 0).UTC().Format(time.RFC3339)
				}
				out = append(out, tsp.FileNode{
					NodeID:   nodeID,
					ParentID: parent,
					RelPath:  relPath,
					Name:     it.FN,
					Size:     it.FS,
					SHA1:     strings.ToLower(it.SHA1),
					IsDir:    isDir,
					ModTime:  modTime,
				})
				if isDir && nodeID != "" {
					if err := walk(nodeID, relPath); err != nil {
						return err
					}
				}
			}
			if len(items) < limit {
				break
			}
			offset += limit
		}
		return nil
	}
	if err := walk(d.rootCID, "/"); err != nil {
		return nil, err
	}
	return out, nil
}

func (d *Driver) Mkdir(parentID, name string) (string, bool, error) {
	if d.mock != nil {
		return d.mock.Mkdir(parentID, name)
	}
	if d.web != nil {
		return d.web.Mkdir(parentID, name)
	}
	var res struct {
		FileID  string `json:"file_id"`
		CID     string `json:"cid"`
		Existed bool   `json:"existed"`
	}
	err := d.apiCall(http.MethodPost, "/folder/add", map[string]string{
		"pid":       d.normCID(parentID),
		"file_name": name,
	}, &res)
	if err != nil {
		return "", false, err
	}
	id := res.FileID
	if id == "" {
		id = res.CID
	}
	return id, res.Existed, nil
}

func (d *Driver) Move(nodeID, dstParentID, newName string) (string, error) {
	if d.mock != nil {
		return d.mock.Move(nodeID, dstParentID, newName)
	}
	if d.web != nil {
		return d.web.Move(nodeID, dstParentID, newName)
	}
	if err := d.apiCall(http.MethodPost, "/ufile/move", map[string]string{
		"file_ids": nodeID,
		"to_cid":   d.normCID(dstParentID),
	}, nil); err != nil {
		return "", err
	}
	if newName != "" {
		if _, err := d.Rename(nodeID, newName); err != nil {
			return "", err
		}
	}
	return nodeID, nil
}

func (d *Driver) BatchMove(nodeIDs []string, dstParentID string) error {
	if d.mock != nil {
		return d.mock.BatchMove(nodeIDs, dstParentID)
	}
	if d.web != nil {
		return d.web.BatchMove(nodeIDs, dstParentID)
	}
	toCID := d.normCID(dstParentID)
	for i := 0; i < len(nodeIDs); i += 100 {
		end := i + 100
		if end > len(nodeIDs) {
			end = len(nodeIDs)
		}
		if err := d.apiCall(http.MethodPost, "/ufile/move", map[string]string{
			"file_ids": strings.Join(nodeIDs[i:end], ","),
			"to_cid":   toCID,
		}, nil); err != nil {
			return err
		}
	}
	return nil
}

func (d *Driver) Rename(nodeID, newName string) (string, error) {
	if d.mock != nil {
		return d.mock.Rename(nodeID, newName)
	}
	if d.web != nil {
		return d.web.Rename(nodeID, newName)
	}
	if err := d.apiCall(http.MethodPost, "/ufile/update", map[string]string{
		"file_id":   nodeID,
		"file_name": newName,
	}, nil); err != nil {
		return "", err
	}
	return nodeID, nil
}

func (d *Driver) Put(parentID, name string, data []byte) (string, error) {
	if d.mock != nil {
		return d.mock.Put(parentID, name, data)
	}
	if d.web != nil {
		return "", fmt.Errorf("fs.put in QR/Cookie mode requires OpenAPI upload token or rapid-upload; use --no-nfo for pure organize/move/rename on 115")
	}
	sum := sha1.Sum(data)
	hexSum := strings.ToUpper(hex.EncodeToString(sum[:]))
	rapid, err := d.RapidUpload(parentID, name, int64(len(data)), hexSum, hexSum)
	if err != nil {
		return "", err
	}
	if rapid.Instant && rapid.FileID != "" {
		return rapid.FileID, nil
	}
	if rapid.UploadURL != "" {
		req, err := http.NewRequest(http.MethodPut, rapid.UploadURL, bytes.NewReader(data))
		if err != nil {
			return "", err
		}
		resp, err := d.http.Do(req)
		if err != nil {
			return "", err
		}
		_ = resp.Body.Close()
		if resp.StatusCode >= 400 {
			return "", fmt.Errorf("115 put upload HTTP %d", resp.StatusCode)
		}
		return rapid.FileID, nil
	}
	return "", fmt.Errorf("115 put failed: no upload URL for %s", name)
}

func (d *Driver) RapidUpload(parentID, name string, size int64, fullSHA1, preSHA1 string) (tsp.RapidUploadResult, error) {
	if d.mock != nil {
		return d.mock.RapidUpload(parentID, name, size, fullSHA1)
	}
	var res struct {
		Status    int    `json:"status"`
		FileID    string `json:"file_id"`
		UploadURL string `json:"upload_url"`
	}
	err := d.apiCall(http.MethodPost, "/upload/init", map[string]string{
		"file_name": name,
		"file_size": strconv.FormatInt(size, 10),
		"target":    "U_1_" + d.normCID(parentID),
		"fileid":    strings.ToUpper(fullSHA1),
		"preid":     strings.ToUpper(preSHA1),
	}, &res)
	if err != nil {
		return tsp.RapidUploadResult{}, err
	}
	return tsp.RapidUploadResult{
		Instant:   res.Status == 2,
		FileID:    res.FileID,
		UploadURL: res.UploadURL,
	}, nil
}

func (d *Driver) Remove(nodeID string) error {
	if d.mock != nil {
		return d.mock.Remove(nodeID)
	}
	if d.web != nil {
		return d.web.Remove(nodeID)
	}
	return d.apiCall(http.MethodPost, "/ufile/delete", map[string]string{
		"file_ids": nodeID,
	}, nil)
}

func (d *Driver) Exists(nodeID string) (bool, error) {
	if d.mock != nil {
		return d.mock.Exists(nodeID)
	}
	if d.web != nil {
		return d.web.Exists(nodeID)
	}
	err := d.apiCall(http.MethodGet, "/ufile/info", map[string]string{
		"file_id": nodeID,
	}, nil)
	return err == nil, nil
}
