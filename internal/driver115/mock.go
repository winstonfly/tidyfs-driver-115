package driver115

import (
	"crypto/sha1"
	"encoding/hex"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/winstonfly/tidyfs-driver-115/internal/tsp"
)

// mockIDStore simulates 115's ID-based (fid/cid) semantics locally so the Go
// plugin can pass `tidyfs driver test` and end-to-end tests completely offline.
type mockIDStore struct {
	mu      sync.Mutex
	rootAbs string
	seq     int64
	nodes   map[string]*mockNode // id -> node
}

type mockNode struct {
	id       string
	parentID string
	name     string
	isDir    bool
	size     int64
	sha1     string
	modTime  string
}

func newMockIDStore(rootDir string) (*mockIDStore, error) {
	abs, err := filepath.Abs(rootDir)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(abs, 0o755); err != nil {
		return nil, err
	}
	m := &mockIDStore{
		rootAbs: abs,
		nodes: map[string]*mockNode{
			"/": {id: "/", parentID: "", name: "", isDir: true, modTime: time.Now().UTC().Format(time.RFC3339)},
		},
	}
	return m, nil
}

func (m *mockIDStore) nextID(prefix string) string {
	m.seq++
	return fmt.Sprintf("%s_%06d", prefix, m.seq)
}

func (m *mockIDStore) relPathLocked(id string) string {
	if id == "/" || id == "" {
		return "/"
	}
	var parts []string
	cur := id
	for cur != "" && cur != "/" {
		n, ok := m.nodes[cur]
		if !ok {
			break
		}
		parts = append([]string{n.name}, parts...)
		cur = n.parentID
	}
	return path.Clean("/" + strings.Join(parts, "/"))
}

func (m *mockIDStore) findChildLocked(parentID, name string) *mockNode {
	if parentID == "" {
		parentID = "/"
	}
	for _, n := range m.nodes {
		if n.parentID == parentID && n.name == name {
			return n
		}
	}
	return nil
}

func (m *mockIDStore) List(ignoreTrash bool) ([]tsp.FileNode, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	var out []tsp.FileNode
	for _, n := range m.nodes {
		if n.id == "/" {
			continue
		}
		rel := m.relPathLocked(n.id)
		if ignoreTrash && (rel == "/"+TrashDirName || strings.HasPrefix(rel, "/"+TrashDirName+"/")) {
			continue
		}
		out = append(out, tsp.FileNode{
			NodeID:   n.id,
			ParentID: n.parentID,
			RelPath:  rel,
			Name:     n.name,
			Size:     n.size,
			SHA1:     n.sha1,
			IsDir:    n.isDir,
			ModTime:  n.modTime,
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].RelPath < out[j].RelPath })
	return out, nil
}

func (m *mockIDStore) Mkdir(parentID, name string) (string, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if parentID == "" {
		parentID = "/"
	}
	if _, ok := m.nodes[parentID]; !ok {
		return "", false, fmt.Errorf("parent dir not found: %s", parentID)
	}
	if existing := m.findChildLocked(parentID, name); existing != nil {
		if !existing.isDir {
			return "", false, fmt.Errorf("target exists and is not a dir: %s", name)
		}
		return existing.id, true, nil
	}
	id := m.nextID("cid")
	m.nodes[id] = &mockNode{
		id:       id,
		parentID: parentID,
		name:     name,
		isDir:    true,
		modTime:  time.Now().UTC().Format(time.RFC3339),
	}
	return id, false, nil
}

func (m *mockIDStore) Put(parentID, name string, data []byte) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if parentID == "" {
		parentID = "/"
	}
	if _, ok := m.nodes[parentID]; !ok {
		return "", fmt.Errorf("parent dir not found: %s", parentID)
	}
	sum := sha1.Sum(data)
	id := m.nextID("fid")
	m.nodes[id] = &mockNode{
		id:       id,
		parentID: parentID,
		name:     name,
		isDir:    false,
		size:     int64(len(data)),
		sha1:     hex.EncodeToString(sum[:]),
		modTime:  time.Now().UTC().Format(time.RFC3339),
	}
	return id, nil
}

func (m *mockIDStore) Rename(nodeID, newName string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	n, ok := m.nodes[nodeID]
	if !ok {
		return "", fmt.Errorf("node not found: %s", nodeID)
	}
	n.name = newName
	return n.id, nil
}

func (m *mockIDStore) Move(nodeID, dstParentID, newName string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if dstParentID == "" {
		dstParentID = "/"
	}
	n, ok := m.nodes[nodeID]
	if !ok {
		return "", fmt.Errorf("node not found: %s", nodeID)
	}
	if _, ok := m.nodes[dstParentID]; !ok {
		return "", fmt.Errorf("dst parent not found: %s", dstParentID)
	}
	n.parentID = dstParentID
	if newName != "" {
		n.name = newName
	}
	return n.id, nil
}

func (m *mockIDStore) BatchMove(nodeIDs []string, dstParentID string) error {
	for _, id := range nodeIDs {
		if _, err := m.Move(id, dstParentID, ""); err != nil {
			return err
		}
	}
	return nil
}

func (m *mockIDStore) RapidUpload(parentID, name string, size int64, fullSHA1 string) (tsp.RapidUploadResult, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if parentID == "" {
		parentID = "/"
	}
	id := m.nextID("fid")
	m.nodes[id] = &mockNode{
		id:       id,
		parentID: parentID,
		name:     name,
		isDir:    false,
		size:     size,
		sha1:     strings.ToLower(fullSHA1),
		modTime:  time.Now().UTC().Format(time.RFC3339),
	}
	return tsp.RapidUploadResult{Instant: true, FileID: id}, nil
}

func (m *mockIDStore) Remove(nodeID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.nodes, nodeID)
	return nil
}

func (m *mockIDStore) Exists(nodeID string) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	_, ok := m.nodes[nodeID]
	return ok, nil
}
