package runninghub

// Standard Model API (v2): hosted models such as sand-ai/magi-2/... are
// called as POST /openapi/v2/<endpoint> with a JSON body and the key as a
// Bearer header (no apiKey in the body). Submit and query answer the same
// envelope: taskId, status, errorCode (empty on success), errorMessage,
// results, failedReason, usage. RunningHub restricts this API to
// Enterprise-Shared API keys (errorCode 1014 otherwise).

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"sort"
	"strings"

	"github.com/QuantumNous/new-api/common"
)

// ModelAPIPath prefixes every Standard Model API path.
const ModelAPIPath = "/openapi/v2/"

// Model API error codes seen on real calls (26/11).
const (
	ModelAPICodeTaskNotFound  = "1004"
	ModelAPICodeInvalidParams = "1007"
	ModelAPICodeAccessDenied  = "1014"
)

// ModelAPIError is a model API answer with an errorCode (or an HTTP error
// without a readable envelope).
type ModelAPIError struct {
	Op         string
	Code       string
	Message    string
	HTTPStatus int
}

func (e *ModelAPIError) Error() string {
	message := strings.TrimSpace(e.Message)
	if message == "" {
		message = "no message"
	}
	if e.Code == "" {
		return fmt.Sprintf("RunningHub %s failed (status %d): %s", e.Op, e.HTTPStatus, message)
	}
	return fmt.Sprintf("RunningHub %s failed (code %s): %s", e.Op, e.Code, message)
}

// ModelOutput is one result file of a model task.
type ModelOutput struct {
	URL  string
	Type string
}

// ModelTask is a submit or query answer. State is one of the Status*
// constants (anything RunningHub sends that is not known counts as queued).
type ModelTask struct {
	TaskID       string
	State        string
	ErrorCode    string
	ErrorMessage string
	FailedReason string
	Outputs      []ModelOutput
	Usage        json.RawMessage
}

// ParseModelTask reads a model API envelope; ok is false when the body is
// not one.
func ParseModelTask(raw []byte) (*ModelTask, bool) {
	var fields map[string]json.RawMessage
	if err := common.Unmarshal(raw, &fields); err != nil {
		return nil, false
	}
	_, hasTaskID := fields["taskId"]
	_, hasStatus := fields["status"]
	_, hasErrorCode := fields["errorCode"]
	if !hasTaskID && !hasStatus && !hasErrorCode {
		return nil, false
	}
	var status, errorMessage string
	_ = common.Unmarshal(fields["status"], &status)
	_ = common.Unmarshal(fields["errorMessage"], &errorMessage)
	task := &ModelTask{
		TaskID:       rawID(fields["taskId"]),
		State:        modelTaskState(status),
		ErrorCode:    rawID(fields["errorCode"]),
		ErrorMessage: strings.TrimSpace(errorMessage),
		FailedReason: describeModelFailure(fields["failedReason"]),
		Outputs:      modelOutputs(fields["results"]),
	}
	if task.ErrorCode == "0" {
		task.ErrorCode = ""
	}
	if usage := bytes.TrimSpace(fields["usage"]); len(usage) > 0 && string(usage) != "null" {
		task.Usage = json.RawMessage(usage)
	}
	return task, true
}

func modelTaskState(status string) string {
	switch strings.ToUpper(strings.TrimSpace(status)) {
	case "SUCCESS", "SUCCEEDED", "COMPLETED":
		return StatusSuccess
	case "FAILED", "FAILURE", "ERROR", "CANCELLED", "CANCELED":
		return StatusFailed
	case "RUNNING", "PROCESSING", "IN_PROGRESS":
		return StatusRunning
	}
	return StatusQueued
}

// describeModelFailure flattens failedReason (text or object) into a line.
func describeModelFailure(raw json.RawMessage) string {
	text := strings.TrimSpace(string(raw))
	if text == "" || text == "null" {
		return ""
	}
	var asText string
	if common.Unmarshal(raw, &asText) == nil {
		return truncate(strings.TrimSpace(asText), 500)
	}
	var fields map[string]any
	if common.Unmarshal(raw, &fields) == nil {
		if len(fields) == 0 {
			return ""
		}
		for _, key := range []string{"exception_message", "exceptionMessage", "message", "reason", "error"} {
			if value := anyString(fields[key]); value != "" {
				return truncate(value, 500)
			}
		}
	}
	return truncate(text, 500)
}

// modelOutputURLKeys are read first, in this order, before any other http(s)
// value of a result item.
var modelOutputURLKeys = []string{"url", "fileUrl", "outputUrl", "downloadUrl", "file_url", "output_url", "download_url"}

// modelOutputs takes the first http(s) URL of every result item (results is
// an array of objects or URLs; a single object is accepted too).
func modelOutputs(raw json.RawMessage) []ModelOutput {
	var value any
	if len(raw) == 0 || common.Unmarshal(raw, &value) != nil {
		return nil
	}
	items, isList := value.([]any)
	if !isList {
		items = []any{value}
	}
	var outputs []ModelOutput
	for _, item := range items {
		url := firstHTTPURL(item)
		if url == "" {
			continue
		}
		output := ModelOutput{URL: url}
		if fields, ok := item.(map[string]any); ok {
			for _, key := range []string{"outputType", "fileType", "type"} {
				if output.Type = anyString(fields[key]); output.Type != "" {
					break
				}
			}
		}
		outputs = append(outputs, output)
	}
	return outputs
}

func firstHTTPURL(value any) string {
	switch typed := value.(type) {
	case string:
		text := strings.TrimSpace(typed)
		if strings.HasPrefix(text, "https://") || strings.HasPrefix(text, "http://") {
			return text
		}
	case []any:
		for _, item := range typed {
			if url := firstHTTPURL(item); url != "" {
				return url
			}
		}
	case map[string]any:
		for _, key := range modelOutputURLKeys {
			if url := firstHTTPURL(typed[key]); url != "" {
				return url
			}
		}
		keys := make([]string, 0, len(typed))
		for key := range typed {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		for _, key := range keys {
			if url := firstHTTPURL(typed[key]); url != "" {
				return url
			}
		}
	}
	return ""
}

func (c *Client) modelAPIRequest(ctx context.Context, path, contentType string, body io.Reader) (int, []byte, error) {
	if c.APIKey == "" {
		return 0, nil, fmt.Errorf("RunningHub API key is not configured")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.BaseURL+path, body)
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Content-Type", contentType)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Authorization", "Bearer "+c.APIKey)
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return 0, nil, fmt.Errorf("RunningHub model API request failed: %w", err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return 0, nil, fmt.Errorf("RunningHub model API read failed: %w", err)
	}
	return resp.StatusCode, raw, nil
}

// UploadModelMedia sends one input file to the model API's media store
// (POST /openapi/v2/media/upload/binary) and returns its download URL, which
// is what a model parameter takes.
func (c *Client) UploadModelMedia(ctx context.Context, filename string, data []byte) (string, error) {
	if int64(len(data)) > MaxUploadBytes {
		return "", &ModelAPIError{Op: "upload", Message: "file is larger than 30 MB"}
	}
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	part, err := writer.CreateFormFile("file", filename)
	if err != nil {
		return "", err
	}
	if _, err := part.Write(data); err != nil {
		return "", err
	}
	if err := writer.Close(); err != nil {
		return "", err
	}
	status, raw, err := c.modelAPIRequest(ctx, ModelAPIPath+"media/upload/binary", writer.FormDataContentType(), &body)
	if err != nil {
		return "", err
	}
	var answer struct {
		Code         json.RawMessage `json:"code"`
		Msg          string          `json:"msg"`
		ErrorCode    json.RawMessage `json:"errorCode"`
		ErrorMessage string          `json:"errorMessage"`
		Data         struct {
			DownloadURL string `json:"download_url"`
		} `json:"data"`
	}
	if err := common.Unmarshal(raw, &answer); err != nil {
		return "", &ModelAPIError{Op: "upload", HTTPStatus: status, Message: "unreadable answer: " + truncate(string(raw), 300)}
	}
	if code := rawID(answer.ErrorCode); code != "" && code != "0" {
		return "", &ModelAPIError{Op: "upload", Code: code, Message: answer.ErrorMessage, HTTPStatus: status}
	}
	if code := rawID(answer.Code); code != "" && code != "0" && code != "200" {
		return "", &ModelAPIError{Op: "upload", Code: code, Message: answer.Msg, HTTPStatus: status}
	}
	if status >= http.StatusBadRequest {
		return "", &ModelAPIError{Op: "upload", HTTPStatus: status, Message: strings.TrimSpace(answer.Msg + " " + answer.ErrorMessage)}
	}
	url := strings.TrimSpace(answer.Data.DownloadURL)
	if !strings.HasPrefix(url, "https://") && !strings.HasPrefix(url, "http://") {
		return "", fmt.Errorf("RunningHub model API upload returned no download_url")
	}
	return url, nil
}

// QueryModelTask reads a model task (POST /openapi/v2/query). An answer with
// an errorCode is returned as a task, not an error, so the caller can tell
// "task not found" from other problems.
func (c *Client) QueryModelTask(ctx context.Context, taskID string) (*ModelTask, error) {
	payload, err := common.Marshal(map[string]any{"taskId": taskID})
	if err != nil {
		return nil, err
	}
	status, raw, err := c.modelAPIRequest(ctx, ModelAPIPath+"query", "application/json", bytes.NewReader(payload))
	if err != nil {
		return nil, err
	}
	task, ok := ParseModelTask(raw)
	if !ok {
		return nil, &ModelAPIError{Op: "query", HTTPStatus: status, Message: "unreadable answer: " + truncate(string(raw), 300)}
	}
	return task, nil
}
