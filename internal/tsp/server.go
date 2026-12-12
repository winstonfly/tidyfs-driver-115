package tsp

import (
	"bufio"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"os"
)

type Capabilities struct {
	IDBased        bool `json:"idBased"`
	BatchMove      bool `json:"batchMove"`
	InstantUpload  bool `json:"instantUpload"`
	ServerSideMove bool `json:"serverSideMove"`
}

type HandshakeResult struct {
	ProtocolVersion string       `json:"protocolVersion"`
	Name            string       `json:"name"`
	Version         string       `json:"version"`
	StoreID         string       `json:"storeId"`
	Root            string       `json:"root"`
	Capabilities    Capabilities `json:"capabilities"`
}

type FileNode struct {
	NodeID   string `json:"nodeId"`
	ParentID string `json:"parentId"`
	RelPath  string `json:"relPath"`
	Name     string `json:"name"`
	Size     int64  `json:"size"`
	SHA1     string `json:"sha1"`
	IsDir    bool   `json:"isDir"`
	ModTime  string `json:"modTime"`
}

type RapidUploadResult struct {
	Instant   bool   `json:"instant"`
	FileID    string `json:"fileId,omitempty"`
	UploadURL string `json:"uploadUrl,omitempty"`
}

// Driver is the minimal Go interface any TSP v1 storage plugin implements.
type Driver interface {
	Handshake(cfg map[string]any) (HandshakeResult, error)
	List(computeSHA1, ignoreTrash bool) ([]FileNode, error)
	Mkdir(parentID, name string) (nodeID string, existed bool, err error)
	Move(nodeID, dstParentID, newName string) (string, error)
	Rename(nodeID, newName string) (string, error)
	Put(parentID, name string, data []byte) (string, error)
	Remove(nodeID string) error
	Exists(nodeID string) (bool, error)
	BatchMove(nodeIDs []string, dstParentID string) error
	RapidUpload(parentID, name string, size int64, sha1, preSHA1 string) (RapidUploadResult, error)
}

type rpcRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params"`
}

type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

// ServeStdio runs the newline-delimited JSON-RPC 2.0 loop over stdin/stdout.
func ServeStdio(d Driver) error {
	scanner := bufio.NewScanner(os.Stdin)
	// Allow large base64 file payloads (up to 32MB per JSON line).
	scanner.Buffer(make([]byte, 64*1024), 32*1024*1024)
	enc := json.NewEncoder(os.Stdout)

	for scanner.Scan() {
		line := scanner.Bytes()
		if len(line) == 0 {
			continue
		}
		var req rpcRequest
		if err := json.Unmarshal(line, &req); err != nil {
			_ = enc.Encode(rpcResponse{
				JSONRPC: "2.0",
				ID:      json.RawMessage("null"),
				Error:   &rpcError{Code: -32700, Message: fmt.Sprintf("parse error: %v", err)},
			})
			continue
		}

		res, err := dispatch(d, req.Method, req.Params)
		if err != nil {
			_ = enc.Encode(rpcResponse{
				JSONRPC: "2.0",
				ID:      req.ID,
				Error:   &rpcError{Code: -32000, Message: err.Error()},
			})
			continue
		}
		_ = enc.Encode(rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result:  res,
		})
	}
	if err := scanner.Err(); err != nil && err != io.EOF {
		return err
	}
	return nil
}

func dispatch(d Driver, method string, raw json.RawMessage) (any, error) {
	switch method {
	case "driver.handshake":
		var p struct {
			Config map[string]any `json:"config"`
		}
		_ = json.Unmarshal(raw, &p)
		return d.Handshake(p.Config)

	case "fs.list":
		var p struct {
			ComputeSHA1 bool `json:"computeSha1"`
			IgnoreTrash bool `json:"ignoreTrash"`
		}
		_ = json.Unmarshal(raw, &p)
		nodes, err := d.List(p.ComputeSHA1, p.IgnoreTrash)
		if err != nil {
			return nil, err
		}
		if nodes == nil {
			nodes = []FileNode{}
		}
		return map[string]any{"nodes": nodes}, nil

	case "fs.mkdir":
		var p struct {
			ParentID string `json:"parentId"`
			Name     string `json:"name"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		nodeID, existed, err := d.Mkdir(p.ParentID, p.Name)
		if err != nil {
			return nil, err
		}
		return map[string]any{"nodeId": nodeID, "existed": existed}, nil

	case "fs.move":
		var p struct {
			NodeID      string `json:"nodeId"`
			DstParentID string `json:"dstParentId"`
			NewName     string `json:"newName"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		id, err := d.Move(p.NodeID, p.DstParentID, p.NewName)
		if err != nil {
			return nil, err
		}
		return map[string]any{"nodeId": id}, nil

	case "fs.rename":
		var p struct {
			NodeID  string `json:"nodeId"`
			NewName string `json:"newName"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		id, err := d.Rename(p.NodeID, p.NewName)
		if err != nil {
			return nil, err
		}
		return map[string]any{"nodeId": id}, nil

	case "fs.put":
		var p struct {
			ParentID   string `json:"parentId"`
			Name       string `json:"name"`
			DataBase64 string `json:"dataBase64"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		data, err := base64.StdEncoding.DecodeString(p.DataBase64)
		if err != nil {
			return nil, fmt.Errorf("decode dataBase64: %w", err)
		}
		id, err := d.Put(p.ParentID, p.Name, data)
		if err != nil {
			return nil, err
		}
		return map[string]any{"nodeId": id}, nil

	case "fs.remove":
		var p struct {
			NodeID string `json:"nodeId"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		if err := d.Remove(p.NodeID); err != nil {
			return nil, err
		}
		return map[string]any{"ok": true}, nil

	case "fs.exists":
		var p struct {
			NodeID string `json:"nodeId"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		ok, err := d.Exists(p.NodeID)
		if err != nil {
			return nil, err
		}
		return map[string]any{"exists": ok}, nil

	case "fs.batch_move":
		var p struct {
			NodeIDs     []string `json:"nodeIds"`
			DstParentID string   `json:"dstParentId"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		if err := d.BatchMove(p.NodeIDs, p.DstParentID); err != nil {
			return nil, err
		}
		return map[string]any{"ok": true}, nil

	case "fs.rapid_upload":
		var p struct {
			ParentID string `json:"parentId"`
			Name     string `json:"name"`
			Size     int64  `json:"size"`
			SHA1     string `json:"sha1"`
			PreSHA1  string `json:"preSha1"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		return d.RapidUpload(p.ParentID, p.Name, p.Size, p.SHA1, p.PreSHA1)

	default:
		return nil, fmt.Errorf("unknown TSP method: %s", method)
	}
}
