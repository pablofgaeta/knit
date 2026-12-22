package acp

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"strings"
)

// ProtocolVersion is the ACP major protocol version negotiated during initialize.
const ProtocolVersion = 1

const (
	// ErrAuthRequiredCode is the JSON-RPC error code returned when ACP authentication is required.
	ErrAuthRequiredCode = -32000
	// ErrMethodNotFoundCode is the standard JSON-RPC 2.0 method-not-found error code.
	ErrMethodNotFoundCode = -32601
)

// RPCError represents a JSON-RPC 2.0 error object returned by an ACP peer.
type RPCError struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data,omitempty"`
}

func (e *RPCError) Error() string {
	if e == nil {
		return ""
	}
	return fmt.Sprintf("acp rpc error %d: %s", e.Code, e.Message)
}

// ClientInfo identifies the ACP client during initialize.
type ClientInfo struct {
	Name    string `json:"name"`
	Version string `json:"version"`
}

// AgentInfo identifies the connected ACP agent.
type AgentInfo struct {
	Name    string `json:"name"`
	Version string `json:"version"`
}

// PromptCapabilities advertises multimodal prompt support.
type PromptCapabilities struct {
	Image           bool `json:"image,omitempty"`
	Audio           bool `json:"audio,omitempty"`
	EmbeddedContext bool `json:"embeddedContext,omitempty"`
}

// AgentCapabilities summarizes agent capabilities returned by initialize.
type AgentCapabilities struct {
	LoadSession        bool               `json:"loadSession,omitempty"`
	PromptCapabilities PromptCapabilities `json:"promptCapabilities,omitempty"`
}

// AuthMethod describes an authentication method advertised by the agent.
type AuthMethod struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
}

// InitializeParams are sent in the ACP initialize request.
type InitializeParams struct {
	ProtocolVersion    int            `json:"protocolVersion"`
	ClientInfo         ClientInfo     `json:"clientInfo"`
	ClientCapabilities map[string]any `json:"clientCapabilities"`
}

// InitializeResult is returned by the ACP initialize response.
type InitializeResult struct {
	ProtocolVersion   int               `json:"protocolVersion"`
	AgentInfo         AgentInfo         `json:"agentInfo"`
	AgentCapabilities AgentCapabilities `json:"agentCapabilities"`
	AuthMethods       []AuthMethod      `json:"authMethods,omitempty"`
}

// AuthenticateParams are sent in the ACP authenticate request.
type AuthenticateParams struct {
	MethodID string `json:"methodId"`
}

// MCPServer configures an MCP server for an ACP session.
type MCPServer struct {
	Name    string   `json:"name"`
	Command string   `json:"command"`
	Args    []string `json:"args,omitempty"`
	Env     []string `json:"env,omitempty"`
}

// NewSessionParams are sent in session/new.
type NewSessionParams struct {
	CWD        string      `json:"cwd"`
	MCPServers []MCPServer `json:"mcpServers"`
}

// SessionMode describes an advertised ACP session mode (e.g. default, auto, plan).
type SessionMode struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
}

// SessionModeState holds the active and available modes returned by session/new.
type SessionModeState struct {
	CurrentModeID  string        `json:"currentModeId,omitempty"`
	AvailableModes []SessionMode `json:"availableModes,omitempty"`
}

// FindMode looks up modeID in AvailableModes (exact match first, then case-insensitive)
// and returns the canonical advertised mode ID.
func (s *SessionModeState) FindMode(modeID string) (string, bool) {
	if s == nil {
		return "", false
	}
	want := strings.TrimSpace(modeID)
	if want == "" {
		return "", false
	}
	for _, m := range s.AvailableModes {
		if m.ID == want {
			return m.ID, true
		}
	}
	for _, m := range s.AvailableModes {
		if strings.EqualFold(strings.TrimSpace(m.ID), want) {
			return m.ID, true
		}
	}
	return "", false
}

// SetSessionModeParams are sent in session/set_mode.
type SetSessionModeParams struct {
	SessionID string `json:"sessionId"`
	ModeID    string `json:"modeId"`
}

// SessionModel describes an advertised ACP session model.
type SessionModel struct {
	ModelID     string `json:"modelId"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
}

// SessionModelState holds the active and available models returned by session/new.
type SessionModelState struct {
	CurrentModelID  string         `json:"currentModelId,omitempty"`
	AvailableModels []SessionModel `json:"availableModels,omitempty"`
}

// FindModel looks up modelID in AvailableModels (exact match first, then case-insensitive)
// and returns the canonical advertised model ID.
func (s *SessionModelState) FindModel(modelID string) (string, bool) {
	if s == nil {
		return "", false
	}
	want := strings.TrimSpace(modelID)
	if want == "" {
		return "", false
	}
	for _, m := range s.AvailableModels {
		if m.ModelID == want {
			return m.ModelID, true
		}
	}
	for _, m := range s.AvailableModels {
		if strings.EqualFold(strings.TrimSpace(m.ModelID), want) {
			return m.ModelID, true
		}
	}
	return "", false
}

// SetSessionModelParams are sent in session/set_model.
type SetSessionModelParams struct {
	SessionID string `json:"sessionId"`
	ModelID   string `json:"modelId"`
}

// NewSessionResult is returned by session/new.
type NewSessionResult struct {
	SessionID string             `json:"sessionId"`
	Modes     *SessionModeState  `json:"modes,omitempty"`
	Models    *SessionModelState `json:"models,omitempty"`
}

// LoadSessionParams are sent in session/load.
type LoadSessionParams struct {
	SessionID  string      `json:"sessionId"`
	CWD        string      `json:"cwd"`
	MCPServers []MCPServer `json:"mcpServers"`
}

// ContentBlock represents a text, image, or resource content block in prompts and updates.
type ContentBlock struct {
	Type     string `json:"type"`
	Text     string `json:"text,omitempty"`
	MimeType string `json:"mimeType,omitempty"`
	Data     string `json:"data,omitempty"`
	URI      string `json:"uri,omitempty"`
	Name     string `json:"name,omitempty"`
}

// TextBlock creates a text content block.
func TextBlock(text string) ContentBlock {
	return ContentBlock{
		Type: "text",
		Text: text,
	}
}

// ImageBlock creates a base64-encoded image content block.
func ImageBlock(mimeType string, raw []byte) ContentBlock {
	return ContentBlock{
		Type:     "image",
		MimeType: mimeType,
		Data:     base64.StdEncoding.EncodeToString(raw),
	}
}

// ImageFileBlock reads an image file from disk and encodes it as an ACP image content block.
func ImageFileBlock(path string) (ContentBlock, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return ContentBlock{}, err
	}
	mimeType := mime.TypeByExtension(strings.ToLower(filepath.Ext(path)))
	if idx := strings.Index(mimeType, ";"); idx >= 0 {
		mimeType = strings.TrimSpace(mimeType[:idx])
	}
	if mimeType == "" {
		mimeType = http.DetectContentType(data)
	}
	return ImageBlock(mimeType, data), nil
}

// ResourceLinkBlock creates a resource_link content block.
func ResourceLinkBlock(uri, name, mimeType string) ContentBlock {
	return ContentBlock{
		Type:     "resource_link",
		URI:      uri,
		Name:     name,
		MimeType: mimeType,
	}
}

// PromptParams are sent in session/prompt.
type PromptParams struct {
	SessionID string         `json:"sessionId"`
	Prompt    []ContentBlock `json:"prompt"`
}

// PromptResult is returned when a prompt turn finishes.
type PromptResult struct {
	StopReason string `json:"stopReason"`
}

// CancelParams are sent in session/cancel notifications.
type CancelParams struct {
	SessionID string `json:"sessionId"`
}

// SessionUpdate represents a normalized session/update notification payload.
type SessionUpdate struct {
	SessionID  string          `json:"sessionId"`
	Kind       string          `json:"kind"`
	Content    *ContentBlock   `json:"content,omitempty"`
	ToolCallID string          `json:"toolCallId,omitempty"`
	Title      string          `json:"title,omitempty"`
	ToolKind   string          `json:"toolKind,omitempty"`
	Status     string          `json:"status,omitempty"`
	Raw        json.RawMessage `json:"raw,omitempty"`
}

type sessionUpdateWire struct {
	SessionID     string          `json:"sessionId"`
	SessionUpdate string          `json:"sessionUpdate"`
	Update        json.RawMessage `json:"update"`
	Content       json.RawMessage `json:"content"`
	ToolCallID    string          `json:"toolCallId"`
	Title         string          `json:"title"`
	Kind          string          `json:"kind"`
	Status        string          `json:"status"`
}

func decodeContentBlock(raw json.RawMessage) *ContentBlock {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return nil
	}
	var blk ContentBlock
	if err := json.Unmarshal(trimmed, &blk); err != nil {
		return nil
	}
	return &blk
}

func parseSessionUpdate(raw json.RawMessage) (SessionUpdate, error) {
	var top sessionUpdateWire
	if err := json.Unmarshal(raw, &top); err != nil {
		return SessionUpdate{}, err
	}

	out := SessionUpdate{
		SessionID: top.SessionID,
		Raw:       append(json.RawMessage(nil), raw...),
	}

	// ACP v1 nests update fields under `update`; also support flat payloads gracefully.
	if len(top.Update) > 0 && string(bytes.TrimSpace(top.Update)) != "null" {
		var nested sessionUpdateWire
		if err := json.Unmarshal(top.Update, &nested); err != nil {
			return SessionUpdate{}, err
		}
		out.Kind = nested.SessionUpdate
		out.Content = decodeContentBlock(nested.Content)
		out.ToolCallID = nested.ToolCallID
		out.Title = nested.Title
		out.ToolKind = nested.Kind
		out.Status = nested.Status
		return out, nil
	}

	out.Kind = top.SessionUpdate
	out.Content = decodeContentBlock(top.Content)
	out.ToolCallID = top.ToolCallID
	out.Title = top.Title
	out.ToolKind = top.Kind
	out.Status = top.Status
	return out, nil
}

// PermissionOption describes a user-selectable choice in session/request_permission.
type PermissionOption struct {
	OptionID string `json:"optionId"`
	Name     string `json:"name"`
	Kind     string `json:"kind,omitempty"`
}

// ToolCallLocation identifies a file path (and optional line) referenced by a tool call.
type ToolCallLocation struct {
	Path string `json:"path"`
	Line int    `json:"line,omitempty"`
}

// PermissionToolCall summarizes the tool call requesting user approval.
type PermissionToolCall struct {
	ToolCallID string             `json:"toolCallId"`
	Title      string             `json:"title"`
	Kind       string             `json:"kind,omitempty"`
	Status     string             `json:"status,omitempty"`
	Locations  []ToolCallLocation `json:"locations,omitempty"`
	RawInput   json.RawMessage    `json:"rawInput,omitempty"`
}

// PermissionRequest is sent by the agent via session/request_permission.
type PermissionRequest struct {
	SessionID string             `json:"sessionId"`
	ToolCall  PermissionToolCall `json:"toolCall"`
	Options   []PermissionOption `json:"options,omitempty"`
}

// PermissionOutcome encodes the client's decision for a permission request.
type PermissionOutcome struct {
	Outcome  string `json:"outcome"`
	OptionID string `json:"optionId,omitempty"`
}

// PermissionResponse is returned to the agent for session/request_permission.
type PermissionResponse struct {
	Outcome PermissionOutcome `json:"outcome"`
}

// SelectPermission builds a PermissionResponse selecting a specific optionId.
func SelectPermission(optionID string) PermissionResponse {
	return PermissionResponse{
		Outcome: PermissionOutcome{
			Outcome:  "selected",
			OptionID: optionID,
		},
	}
}

// CancelPermission builds a PermissionResponse cancelling/denying the request.
func CancelPermission() PermissionResponse {
	return PermissionResponse{
		Outcome: PermissionOutcome{
			Outcome: "cancelled",
		},
	}
}
