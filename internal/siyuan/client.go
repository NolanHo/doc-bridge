// Package siyuan implements the SiYuan Note backend via the Kernel HTTP API.
package siyuan

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

type APIError struct {
	Endpoint string
	Code     int
	Message  string
}

func (e *APIError) Error() string {
	return fmt.Sprintf("siyuan API %s failed (code=%d): %s", e.Endpoint, e.Code, e.Message)
}

type Client struct {
	BaseURL string
	Token   string
	HTTP    *http.Client
}

func NewClient(baseURL, token string) *Client {
	if baseURL == "" {
		baseURL = os.Getenv("SIYUAN_API_URL")
	}
	if baseURL == "" {
		baseURL = "http://127.0.0.1:6806"
	}
	if token == "" {
		token = os.Getenv("SIYUAN_API_TOKEN")
	}
	// Explicit Transport with nil Proxy so loopback / SSH-tunnel requests never detour through HTTP_PROXY.
	tr := &http.Transport{
		Proxy:               nil,
		MaxIdleConns:        16,
		IdleConnTimeout:     60 * time.Second,
		TLSHandshakeTimeout: 10 * time.Second,
	}
	return &Client{
		BaseURL: strings.TrimRight(baseURL, "/"),
		Token:   token,
		HTTP:    &http.Client{Transport: tr, Timeout: 30 * time.Second},
	}
}

type apiEnvelope struct {
	Code int             `json:"code"`
	Msg  string          `json:"msg"`
	Data json.RawMessage `json:"data"`
}

func (c *Client) post(ctx context.Context, endpoint string, payload any, out any) error {
	var body io.Reader
	if payload == nil {
		body = bytes.NewReader([]byte("{}"))
	} else {
		b, err := json.Marshal(payload)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.BaseURL+endpoint, body)
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	if c.Token != "" {
		req.Header.Set("Authorization", "Token "+c.Token)
	}

	resp, err := c.HTTP.Do(req)
	if err != nil {
		return &APIError{Endpoint: endpoint, Code: -1, Message: err.Error()}
	}
	defer resp.Body.Close()

	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return &APIError{Endpoint: endpoint, Code: resp.StatusCode, Message: err.Error()}
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		msg := string(raw)
		if len(msg) > 300 {
			msg = msg[:300]
		}
		return &APIError{Endpoint: endpoint, Code: resp.StatusCode, Message: fmt.Sprintf("HTTP %d: %s", resp.StatusCode, msg)}
	}

	var env apiEnvelope
	if err := json.Unmarshal(raw, &env); err != nil {
		msg := string(raw)
		if len(msg) > 200 {
			msg = msg[:200]
		}
		return &APIError{Endpoint: endpoint, Code: -1, Message: "non-JSON response: " + msg}
	}
	if env.Code != 0 {
		return &APIError{Endpoint: endpoint, Code: env.Code, Message: env.Msg}
	}
	if out != nil && len(env.Data) > 0 && string(env.Data) != "null" {
		if err := json.Unmarshal(env.Data, out); err != nil {
			return fmt.Errorf("decode %s data: %w", endpoint, err)
		}
	}
	return nil
}

type Notebook struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Closed bool   `json:"closed"`
}

func (c *Client) Version(ctx context.Context) (string, error) {
	var ver string
	err := c.post(ctx, "/api/system/version", nil, &ver)
	return ver, err
}

func (c *Client) ListNotebooks(ctx context.Context, includeClosed bool) ([]Notebook, error) {
	var resp struct {
		Notebooks []Notebook `json:"notebooks"`
	}
	if err := c.post(ctx, "/api/notebook/lsNotebooks", nil, &resp); err != nil {
		return nil, err
	}
	if includeClosed {
		return resp.Notebooks, nil
	}
	var out []Notebook
	for _, nb := range resp.Notebooks {
		if !nb.Closed {
			out = append(out, nb)
		}
	}
	return out, nil
}

func (c *Client) ResolveNotebookID(ctx context.Context, notebook string) (string, error) {
	nbs, err := c.ListNotebooks(ctx, true)
	if err != nil {
		return "", err
	}
	for _, nb := range nbs {
		if nb.ID == notebook {
			return nb.ID, nil
		}
	}
	var matches []Notebook
	for _, nb := range nbs {
		if nb.Name == notebook {
			matches = append(matches, nb)
		}
	}
	if len(matches) == 1 {
		return matches[0].ID, nil
	}
	if len(matches) > 1 {
		ids := make([]string, len(matches))
		for i, m := range matches {
			ids[i] = m.ID
		}
		return "", &APIError{Endpoint: "/api/notebook/lsNotebooks", Code: -1, Message: fmt.Sprintf("ambiguous notebook name %q; pass ID (%s)", notebook, strings.Join(ids, ", "))}
	}
	return "", &APIError{Endpoint: "/api/notebook/lsNotebooks", Code: -1, Message: fmt.Sprintf("notebook not found: %q", notebook)}
}

func (c *Client) GetIDsByHPath(ctx context.Context, notebookID, hpath string) ([]string, error) {
	if !strings.HasPrefix(hpath, "/") {
		hpath = "/" + hpath
	}
	var ids []string
	err := c.post(ctx, "/api/filetree/getIDsByHPath", map[string]any{"notebook": notebookID, "path": hpath}, &ids)
	return ids, err
}

func (c *Client) GetHPathByID(ctx context.Context, docID string) (string, error) {
	var hpath string
	err := c.post(ctx, "/api/filetree/getHPathByID", map[string]any{"id": docID}, &hpath)
	return hpath, err
}

func (c *Client) CreateDocWithMD(ctx context.Context, notebookID, hpath, markdown string) (string, error) {
	if !strings.HasPrefix(hpath, "/") {
		hpath = "/" + hpath
	}
	var docID string
	err := c.post(ctx, "/api/filetree/createDocWithMd", map[string]any{
		"notebook": notebookID,
		"path":     hpath,
		"markdown": markdown,
	}, &docID)
	return docID, err
}

func (c *Client) RemoveDocByID(ctx context.Context, docID string) error {
	return c.post(ctx, "/api/filetree/removeDocByID", map[string]any{"id": docID}, nil)
}

type ExportedMD struct {
	HPath   string `json:"hPath"`
	Content string `json:"content"`
}

func (c *Client) ExportMDContent(ctx context.Context, docID string) (ExportedMD, error) {
	var out ExportedMD
	err := c.post(ctx, "/api/export/exportMdContent", map[string]any{"id": docID}, &out)
	return out, err
}

type ChildBlock struct {
	ID      string `json:"id"`
	Type    string `json:"type"`
	SubType string `json:"subType"`
	Content string `json:"content"`
}

func (c *Client) GetChildBlocks(ctx context.Context, blockID string) ([]ChildBlock, error) {
	var out []ChildBlock
	err := c.post(ctx, "/api/block/getChildBlocks", map[string]any{"id": blockID}, &out)
	return out, err
}

type BlockKramdown struct {
	ID       string `json:"id"`
	Kramdown string `json:"kramdown"`
}

func (c *Client) GetBlockKramdown(ctx context.Context, blockID string) (BlockKramdown, error) {
	var out BlockKramdown
	err := c.post(ctx, "/api/block/getBlockKramdown", map[string]any{"id": blockID}, &out)
	return out, err
}

type BlockInfo struct {
	Box    string `json:"box"`
	Path   string `json:"path"`
	RootID string `json:"rootID"`
}

func (c *Client) GetBlockInfo(ctx context.Context, blockID string) (BlockInfo, error) {
	var out BlockInfo
	err := c.post(ctx, "/api/block/getBlockInfo", map[string]any{"id": blockID}, &out)
	return out, err
}

type OutlineNode struct {
	ID       string        `json:"id"`
	Name     string        `json:"name"`
	SubType  string        `json:"subType"`
	Depth    int           `json:"depth"`
	Blocks   []OutlineNode `json:"blocks"`
	Children []OutlineNode `json:"children"`
}

func (c *Client) GetDocOutline(ctx context.Context, docID string) ([]OutlineNode, error) {
	var out []OutlineNode
	err := c.post(ctx, "/api/outline/getDocOutline", map[string]any{"id": docID}, &out)
	return out, err
}

type txResult struct {
	DoOperations []struct {
		ID string `json:"id"`
	} `json:"doOperations"`
}

func extractCreatedIDs(txs []txResult) []string {
	var ids []string
	for _, tx := range txs {
		for _, op := range tx.DoOperations {
			if op.ID != "" {
				ids = append(ids, op.ID)
			}
		}
	}
	return ids
}

func (c *Client) UpdateBlock(ctx context.Context, blockID, data, dataType string) ([]string, error) {
	if dataType == "" {
		dataType = "markdown"
	}
	var txs []txResult
	err := c.post(ctx, "/api/block/updateBlock", map[string]any{"id": blockID, "dataType": dataType, "data": data}, &txs)
	return extractCreatedIDs(txs), err
}

func (c *Client) AppendBlock(ctx context.Context, parentID, data, dataType string) ([]string, error) {
	if dataType == "" {
		dataType = "markdown"
	}
	var txs []txResult
	err := c.post(ctx, "/api/block/appendBlock", map[string]any{"parentID": parentID, "dataType": dataType, "data": data}, &txs)
	return extractCreatedIDs(txs), err
}

func (c *Client) PrependBlock(ctx context.Context, parentID, data, dataType string) ([]string, error) {
	if dataType == "" {
		dataType = "markdown"
	}
	var txs []txResult
	err := c.post(ctx, "/api/block/prependBlock", map[string]any{"parentID": parentID, "dataType": dataType, "data": data}, &txs)
	return extractCreatedIDs(txs), err
}

func (c *Client) InsertBlock(ctx context.Context, data, dataType, nextID, previousID, parentID string) ([]string, error) {
	if dataType == "" {
		dataType = "markdown"
	}
	var txs []txResult
	err := c.post(ctx, "/api/block/insertBlock", map[string]any{
		"dataType":   dataType,
		"data":       data,
		"nextID":     nextID,
		"previousID": previousID,
		"parentID":   parentID,
	}, &txs)
	return extractCreatedIDs(txs), err
}

func (c *Client) DeleteBlock(ctx context.Context, blockID string) error {
	return c.post(ctx, "/api/block/deleteBlock", map[string]any{"id": blockID}, nil)
}

func (c *Client) GetBlockAttrs(ctx context.Context, blockID string) (map[string]string, error) {
	var out map[string]string
	err := c.post(ctx, "/api/attr/getBlockAttrs", map[string]any{"id": blockID}, &out)
	if out == nil {
		out = map[string]string{}
	}
	return out, err
}

func (c *Client) SetBlockAttrs(ctx context.Context, blockID string, attrs map[string]string) error {
	return c.post(ctx, "/api/attr/setBlockAttrs", map[string]any{"id": blockID, "attrs": attrs}, nil)
}

func (c *Client) SQL(ctx context.Context, stmt string) ([]map[string]any, error) {
	var out []map[string]any
	err := c.post(ctx, "/api/query/sql", map[string]any{"stmt": stmt}, &out)
	return out, err
}

func (c *Client) UploadAsset(ctx context.Context, localPath, assetsDirPath string) (string, error) {
	if assetsDirPath == "" {
		assetsDirPath = "/assets/"
	}
	fbytes, err := os.ReadFile(localPath)
	if err != nil {
		return "", err
	}

	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	if err := mw.WriteField("assetsDirPath", assetsDirPath); err != nil {
		return "", err
	}
	fw, err := mw.CreateFormFile("file[]", filepath.Base(localPath))
	if err != nil {
		return "", err
	}
	if _, err := fw.Write(fbytes); err != nil {
		return "", err
	}
	if err := mw.Close(); err != nil {
		return "", err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.BaseURL+"/api/asset/upload", &buf)
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", mw.FormDataContentType())
	if c.Token != "" {
		req.Header.Set("Authorization", "Token "+c.Token)
	}

	resp, err := c.HTTP.Do(req)
	if err != nil {
		return "", &APIError{Endpoint: "/api/asset/upload", Code: -1, Message: err.Error()}
	}
	defer resp.Body.Close()

	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return "", err
	}
	var env apiEnvelope
	if err := json.Unmarshal(raw, &env); err != nil {
		return "", err
	}
	if env.Code != 0 {
		return "", &APIError{Endpoint: "/api/asset/upload", Code: env.Code, Message: env.Msg}
	}
	var data struct {
		SuccMap  map[string]string `json:"succMap"`
		ErrFiles []string          `json:"errFiles"`
	}
	if err := json.Unmarshal(env.Data, &data); err != nil {
		return "", err
	}
	for _, remotePath := range data.SuccMap {
		return remotePath, nil
	}
	return "", &APIError{Endpoint: "/api/asset/upload", Code: -1, Message: fmt.Sprintf("upload failed for %v", data.ErrFiles)}
}

func (c *Client) RemoveFile(ctx context.Context, workspacePath string) error {
	return c.post(ctx, "/api/file/removeFile", map[string]any{"path": workspacePath}, nil)
}

// GetFile downloads raw bytes of a file relative to SiYuan workspace root (e.g. `/data/assets/foo.png`).
func (c *Client) GetFile(ctx context.Context, workspacePath string) ([]byte, error) {
	body, err := json.Marshal(map[string]any{"path": workspacePath})
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.BaseURL+"/api/file/getFile", bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	if c.Token != "" {
		req.Header.Set("Authorization", "Token "+c.Token)
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return nil, &APIError{Endpoint: "/api/file/getFile", Code: -1, Message: err.Error()}
	}
	defer resp.Body.Close()

	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, &APIError{Endpoint: "/api/file/getFile", Code: resp.StatusCode, Message: fmt.Sprintf("HTTP %d", resp.StatusCode)}
	}
	// SiYuan returns HTTP 200 with JSON {"code":404,...} if the file does not exist.
	if resp.Header.Get("Content-Type") == "application/json" || (len(raw) > 0 && raw[0] == '{' && bytes.Contains(raw, []byte(`"code":`))) {
		var env apiEnvelope
		if json.Unmarshal(raw, &env) == nil && env.Code != 0 {
			return nil, &APIError{Endpoint: "/api/file/getFile", Code: env.Code, Message: env.Msg}
		}
	}
	return raw, nil
}
