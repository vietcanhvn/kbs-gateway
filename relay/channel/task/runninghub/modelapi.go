package runninghub

// RunningHub Standard Model API (v2). A registry row whose input mapping has
// an "api" object runs a hosted model endpoint instead of a workflow: data URL
// media go to the v2 upload, the body comes from api.params, the submit goes
// to /openapi/v2/<endpoint> and the task is polled with /openapi/v2/query.
// The workflow path is untouched; each adaptor method branches here once.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"path"
	"strings"
	"time"

	"github.com/QuantumNous/new-api/common"
	taskdto "github.com/QuantumNous/new-api/dto"
	"github.com/QuantumNous/new-api/pkg/mediaworkflow"
	rh "github.com/QuantumNous/new-api/pkg/mediaworkflow/runninghub"
	"github.com/QuantumNous/new-api/relay/channel"
	"github.com/QuantumNous/new-api/relay/channel/task/taskcommon"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/service"

	"github.com/gin-gonic/gin"
)

// modelAPITaskPrefix marks the upstream task ID of a model API task
// ("api:<taskId>|<kind>|") so polling and cancel use the v2 API.
const modelAPITaskPrefix = "api:"

// modelAPISubmit is what BuildRequestBody leaves for BuildRequestURL,
// DoRequest and DoResponse of the same submit.
type modelAPISubmit struct {
	endpoint string
	kind     string
}

// modelAPIPollResult is pollResult plus the usage RunningHub reports for the
// task (e.g. chargedPoint), kept in the task data.
type modelAPIPollResult struct {
	pollResult
	Usage json.RawMessage `json:"usage,omitempty"`
}

// modelAPISeconds is what an API model renders and what is billed: the
// requested seconds within the duration parameter's bounds, its default when
// none is requested.
func modelAPISeconds(api *mediaworkflow.ModelAPI, requested int) int {
	bounds := mediaworkflow.InputMapping{}
	if param := api.Param(mediaworkflow.RoleDuration); param != nil {
		bounds.Inputs = []mediaworkflow.InputBinding{{Role: mediaworkflow.RoleDuration, Min: param.Min, Max: param.Max}}
	}
	return BilledSeconds(bounds, requested, api.DefaultSeconds())
}

// modelAPIBilling: per_second rows multiply the model price by the rendered
// seconds; a resolution tier listed in resolution_prices applies its
// multiplier to the value actually sent.
func modelAPIBilling(mapping mediaworkflow.InputMapping, inputs Inputs) map[string]float64 {
	billing := map[string]float64{}
	if mapping.Billing == "per_second" {
		billing["seconds"] = float64(modelAPISeconds(mapping.API, inputs.Duration))
	}
	sent := strings.ToLower(mapping.API.SentResolution(inputs.Resolution))
	if ratio := mapping.ResolutionPrices[sent]; ratio > 0 && ratio != 1 {
		billing["resolution"] = math.Round(ratio*1000) / 1000
	}
	if len(billing) == 0 {
		return nil
	}
	return billing
}

func (a *TaskAdaptor) buildModelAPIBody(c *gin.Context, info *relaycommon.RelayInfo, workflow *Workflow, req relaycommon.TaskSubmitReq, inputs Inputs) (io.Reader, error) {
	api := workflow.Mapping.API
	var metadata struct {
		GenerateAudio *bool `json:"generate_audio,omitempty"`
	}
	if err := taskcommon.UnmarshalMetadata(req.Metadata, &metadata); err != nil {
		return nil, localRequestError(err)
	}
	client, err := a.client(info.ChannelSetting.Proxy)
	if err != nil {
		return nil, err
	}
	read := a.readMedia
	if read == nil {
		read = ReadMediaInput
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Minute)
	defer cancel()
	request := mediaworkflow.APIRequest{
		MediaRequest: mediaworkflow.MediaRequest{
			Prompt:         workflow.Template.Render(inputs.Prompt),
			NegativePrompt: inputs.NegativePrompt,
			Images:         inputs.Images,
			Videos:         inputs.Videos,
			Audios:         inputs.Audios,
			LastFrame:      inputs.LastFrame,
			Duration:       modelAPISeconds(api, inputs.Duration),
			Width:          inputs.Width,
			Height:         inputs.Height,
			Ratio:          inputs.Ratio,
			Resolution:     inputs.Resolution,
			Seed:           inputs.Seed,
		},
		GenerateAudio: metadata.GenerateAudio,
	}
	body, err := api.BuildBody(request, func(kind, item string) (string, error) {
		return modelAPIMediaURL(ctx, client, read, kind, item)
	})
	if err != nil {
		return nil, classifyModelAPIError(err)
	}
	payload, err := common.Marshal(body)
	if err != nil {
		return nil, err
	}
	a.modelAPI = &modelAPISubmit{endpoint: api.Endpoint, kind: workflow.MediaKind}
	return bytes.NewReader(payload), nil
}

// modelAPIMediaURL is the URL a model fetches an input from: http(s) links as
// sent, data URLs after the v2 upload.
func modelAPIMediaURL(ctx context.Context, client *rh.Client, read MediaReader, kind, item string) (string, error) {
	item = strings.TrimSpace(item)
	if strings.HasPrefix(item, "https://") || strings.HasPrefix(item, "http://") {
		return item, nil
	}
	if !strings.HasPrefix(item, "data:") {
		return "", &mediaworkflow.RequestError{Message: fmt.Sprintf("unsupported %s input: only data URLs and http(s) URLs are accepted", kind)}
	}
	filename, data, err := read(ctx, item, kind)
	if err != nil {
		return "", &mediaworkflow.RequestError{Message: fmt.Sprintf("read %s input: %v", kind, err)}
	}
	return client.UploadModelMedia(ctx, filename, data)
}

// modelAPIErrorStatus maps a model API error onto the status the task relay
// reports: request validation is the client's 400; a key the model API does
// not accept (1014 Enterprise-Shared keys only, 401/403) is 503 so another
// channel can take the request; anything else is a 502.
func modelAPIErrorStatus(apiErr *rh.ModelAPIError) int {
	switch {
	case apiErr.Code == rh.ModelAPICodeInvalidParams || (apiErr.Code == "" && apiErr.HTTPStatus == http.StatusBadRequest):
		return http.StatusBadRequest
	case apiErr.Code == rh.ModelAPICodeAccessDenied || apiErr.HTTPStatus == http.StatusUnauthorized || apiErr.HTTPStatus == http.StatusForbidden:
		return http.StatusServiceUnavailable
	case apiErr.HTTPStatus == http.StatusTooManyRequests:
		return http.StatusTooManyRequests
	}
	return http.StatusBadGateway
}

func classifyModelAPIError(err error) error {
	var apiErr *rh.ModelAPIError
	if errors.As(err, &apiErr) {
		status := modelAPIErrorStatus(apiErr)
		return &taskBuildError{code: "runninghub_submit_failed", message: apiErr.Error(), statusCode: status, local: status == http.StatusBadRequest}
	}
	return classifyBuildError(err)
}

// doModelAPIRequest sends the submit. An error answer that comes with an HTTP
// error status is mapped here; the relay would pass its raw body on.
func (a *TaskAdaptor) doModelAPIRequest(c *gin.Context, info *relaycommon.RelayInfo, requestBody io.Reader) (*http.Response, error) {
	resp, err := channel.DoTaskApiRequest(a, c, info, requestBody)
	if err != nil || resp.StatusCode == http.StatusOK {
		return resp, err
	}
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	_ = resp.Body.Close()
	apiErr := &rh.ModelAPIError{Op: "submit", HTTPStatus: resp.StatusCode, Message: strings.TrimSpace(string(raw))}
	if task, ok := rh.ParseModelTask(raw); ok {
		apiErr.Code, apiErr.Message = task.ErrorCode, task.ErrorMessage
	}
	if len(apiErr.Message) > 500 {
		apiErr.Message = apiErr.Message[:500] + "..."
	}
	return nil, classifyModelAPIError(apiErr)
}

func (a *TaskAdaptor) modelAPIResponse(c *gin.Context, resp *http.Response, info *relaycommon.RelayInfo) (string, []byte, *taskdto.TaskError) {
	raw, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if err != nil {
		return "", nil, service.TaskErrorWrapper(err, "read_response_body_failed", http.StatusInternalServerError)
	}
	task, ok := rh.ParseModelTask(raw)
	if !ok {
		return "", nil, service.TaskErrorWrapper(fmt.Errorf("RunningHub model API submit returned an unreadable body"), "runninghub_bad_response", http.StatusBadGateway)
	}
	if task.ErrorCode != "" {
		apiErr := &rh.ModelAPIError{Op: "submit", Code: task.ErrorCode, Message: task.ErrorMessage, HTTPStatus: resp.StatusCode}
		return "", nil, service.TaskErrorWrapper(classifyModelAPIError(apiErr), "runninghub_submit_failed", http.StatusBadGateway)
	}
	if task.TaskID == "" {
		return "", nil, service.TaskErrorWrapper(fmt.Errorf("RunningHub model API submit returned no taskId"), "runninghub_bad_response", http.StatusBadGateway)
	}
	ov := dto.NewOpenAIVideo()
	ov.ID = info.PublicTaskID
	ov.TaskID = info.PublicTaskID
	ov.CreatedAt = time.Now().Unix()
	ov.Model = info.OriginModelName
	c.JSON(http.StatusOK, ov)

	data, _ := common.Marshal(pollResult{RHTaskID: task.TaskID, Status: "queued", Kind: a.modelAPI.kind})
	return modelAPITaskPrefix + UpstreamTaskID(task.TaskID, a.modelAPI.kind, nil), data, nil
}

// fetchModelAPITask polls a model API task and answers in the pollResult
// shape ParseTaskResult reads for workflow tasks too.
func (a *TaskAdaptor) fetchModelAPITask(baseURL, key, upstreamID, proxy string) (*http.Response, error) {
	taskID, kind, _ := ParseUpstreamTaskID(upstreamID)
	if taskID == "" {
		return nil, fmt.Errorf("invalid task_id")
	}
	httpClient := a.httpClient
	if httpClient == nil {
		var err error
		if httpClient, err = service.GetHttpClientWithProxy(proxy); err != nil {
			return nil, fmt.Errorf("new proxy http client failed: %w", err)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	task, err := rh.New(baseURL, key, httpClient).QueryModelTask(ctx, taskID)
	if err != nil {
		return nil, err
	}
	result := modelAPIPollResult{pollResult: pollResult{RHTaskID: taskID, Kind: kind}, Usage: task.Usage}
	switch {
	case task.State == rh.StatusSuccess:
		output, ok := pickModelOutput(task.Outputs, kind)
		if !ok {
			result.Status = "failed"
			result.Reason = "RunningHub task finished without a usable output file"
			break
		}
		result.Status = "succeeded"
		result.URL = output.URL
		result.Kind = firstNonEmpty(modelOutputKind(output), kind)
	case task.State == rh.StatusFailed:
		result.Status = "failed"
		result.Reason = "RunningHub task failed: " + firstNonEmpty(task.ErrorMessage, task.FailedReason, "no reason given")
	case task.ErrorCode == rh.ModelAPICodeTaskNotFound:
		result.Status = "failed"
		result.Reason = (&rh.ModelAPIError{Op: "query", Code: task.ErrorCode, Message: task.ErrorMessage}).Error()
	case task.ErrorCode != "":
		return nil, &rh.ModelAPIError{Op: "query", Code: task.ErrorCode, Message: task.ErrorMessage}
	case task.State == rh.StatusRunning:
		result.Status = "running"
	default:
		result.Status = "queued"
	}
	data, err := common.Marshal(result)
	if err != nil {
		return nil, err
	}
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(bytes.NewReader(data))}, nil
}

// pickModelOutput prefers the first result of the row's media kind (a model
// may also return a cover picture), else the first result.
func pickModelOutput(outputs []rh.ModelOutput, kind string) (rh.ModelOutput, bool) {
	if len(outputs) == 0 {
		return rh.ModelOutput{}, false
	}
	for _, output := range outputs {
		if modelOutputKind(output) == kind {
			return output, true
		}
	}
	return outputs[0], true
}

// modelOutputKind reads a result's kind from its type ("video", "mp4") or
// the extension of its URL.
func modelOutputKind(output rh.ModelOutput) string {
	switch kind := strings.ToLower(strings.TrimSpace(output.Type)); kind {
	case mediaworkflow.KindImage, mediaworkflow.KindVideo, mediaworkflow.KindAudio:
		return kind
	}
	if kind := OutputKind(output.Type); kind != "" {
		return kind
	}
	if parsed, err := url.Parse(output.URL); err == nil {
		return OutputKind(path.Ext(parsed.Path))
	}
	return ""
}
