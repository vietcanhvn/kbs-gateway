package runninghub

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/relay/channel"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/service"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const modelAPIQueued = `{"taskId":"2001","status":"QUEUED","errorCode":"","errorMessage":"","results":null,"clientId":"","promptTips":"","failedReason":{},"usage":null,"parentTaskId":null,"taskUsageList":null}`

// The 1014 answer RunningHub gave on 26/11 for a key that is not Enterprise-Shared.
const modelAPIAccessDenied = `{"taskId":"","status":"","errorCode":"1014","errorMessage":"Access Denied: Standard Model API is restricted to Enterprise-Shared API Keys only.|访问被拒绝","results":null,"clientId":"","promptTips":"","failedReason":{},"usage":null,"parentTaskId":null,"taskUsageList":null}`

type modelAPISubmitted struct {
	path string
	body map[string]any
}

// fakeModelAPI is a scripted RunningHub Standard Model API (v2).
type fakeModelAPI struct {
	mu           sync.Mutex
	uploads      []string
	uploadAnswer string
	submitted    []modelAPISubmitted
	submitStatus int
	submitAnswer string
	queries      []string // returned in order by /query; the last one repeats
	queried      []any
}

func (f *fakeModelAPI) handler(t *testing.T) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		assert.Equal(t, "Bearer rh-key", r.Header.Get("Authorization"))
		if r.URL.Path == "/openapi/v2/media/upload/binary" {
			assert.NoError(t, r.ParseMultipartForm(1<<20))
			assert.Empty(t, r.FormValue("apiKey"), "the model API takes the key as a Bearer header only")
			_, header, err := r.FormFile("file")
			assert.NoError(t, err)
			f.uploads = append(f.uploads, header.Filename)
			if f.uploadAnswer != "" {
				_, _ = io.WriteString(w, f.uploadAnswer)
				return
			}
			_, _ = fmt.Fprintf(w, `{"code":0,"msg":"success","data":{"type":"image","download_url":"https://rh.example/input/openapi/%d-%s","fileName":"openapi/x","size":"176"}}`, len(f.uploads), header.Filename)
			return
		}
		body := map[string]any{}
		raw, _ := io.ReadAll(r.Body)
		assert.NoError(t, common.Unmarshal(raw, &body))
		assert.NotContains(t, body, "apiKey")
		switch {
		case r.URL.Path == "/openapi/v2/query":
			f.queried = append(f.queried, body["taskId"])
			answer := f.queries[0]
			if len(f.queries) > 1 {
				f.queries = f.queries[1:]
			}
			_, _ = io.WriteString(w, answer)
		case strings.HasPrefix(r.URL.Path, "/openapi/v2/"):
			f.submitted = append(f.submitted, modelAPISubmitted{path: r.URL.Path, body: body})
			if f.submitStatus != 0 {
				w.WriteHeader(f.submitStatus)
			}
			answer := f.submitAnswer
			if answer == "" {
				answer = modelAPIQueued
			}
			_, _ = io.WriteString(w, answer)
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
		}
	}
}

// seedMagi2Rows registers the three MAGI-2 rows exactly as the admin API
// would receive them (testdata/magi2_model_api_rows.json).
func seedMagi2Rows(t *testing.T) {
	t.Helper()
	raw, err := os.ReadFile("testdata/magi2_model_api_rows.json")
	require.NoError(t, err)
	var rows []struct {
		ModelName    string          `json:"model_name"`
		Title        string          `json:"title"`
		WorkflowID   string          `json:"workflow_id"`
		MediaKind    string          `json:"media_kind"`
		Executor     string          `json:"executor"`
		Enabled      bool            `json:"enabled"`
		InputMapping json.RawMessage `json:"input_mapping"`
	}
	require.NoError(t, common.Unmarshal(raw, &rows))
	require.Len(t, rows, 3)
	for _, row := range rows {
		require.NoError(t, (&model.MediaWorkflow{
			ModelName: row.ModelName, Title: row.Title, WorkflowID: row.WorkflowID, MediaKind: row.MediaKind,
			Executor: row.Executor, InputMapping: string(row.InputMapping), OutputNodes: "[]", PromptTemplate: "{}", Enabled: row.Enabled,
		}).Insert())
	}
}

// seedHappyWanRows registers the six HappyWan rows exactly as the admin API
// would receive them (testdata/happywan_model_api_rows.json).
func seedHappyWanRows(t *testing.T) {
	t.Helper()
	raw, err := os.ReadFile("testdata/happywan_model_api_rows.json")
	require.NoError(t, err)
	var rows []struct {
		ModelName    string          `json:"model_name"`
		Title        string          `json:"title"`
		WorkflowID   string          `json:"workflow_id"`
		MediaKind    string          `json:"media_kind"`
		Executor     string          `json:"executor"`
		Enabled      bool            `json:"enabled"`
		InputMapping json.RawMessage `json:"input_mapping"`
	}
	require.NoError(t, common.Unmarshal(raw, &rows))
	require.Len(t, rows, 6)
	for _, row := range rows {
		require.NoError(t, (&model.MediaWorkflow{
			ModelName: row.ModelName, Title: row.Title, WorkflowID: row.WorkflowID, MediaKind: row.MediaKind,
			Executor: row.Executor, InputMapping: string(row.InputMapping), OutputNodes: "[]", PromptTemplate: "{}", Enabled: row.Enabled,
		}).Insert())
	}
}

func modelAPIRelayInfo(serverURL, modelName string) *relaycommon.RelayInfo {
	return &relaycommon.RelayInfo{
		OriginModelName: modelName,
		TaskRelayInfo:   &relaycommon.TaskRelayInfo{PublicTaskID: "task_public_magi"},
		ChannelMeta:     &relaycommon.ChannelMeta{ChannelBaseUrl: serverURL, ApiKey: "rh-key", UpstreamModelName: modelName},
	}
}

// submitModelAPITask runs the adaptor steps of RelayTaskSubmit in order.
func submitModelAPITask(t *testing.T, server *httptest.Server, request map[string]any) (*TaskAdaptor, *httptest.ResponseRecorder, map[string]float64, string, []byte, error) {
	t.Helper()
	body, err := common.Marshal(request)
	require.NoError(t, err)
	c, recorder := newTaskContext(t, string(body))
	info := modelAPIRelayInfo(server.URL, request["model"].(string))
	adaptor := &TaskAdaptor{httpClient: server.Client()}
	adaptor.Init(info)
	require.Nil(t, adaptor.ValidateRequestAndSetAction(c, info))
	billing := adaptor.EstimateBilling(c, info)
	reader, err := adaptor.BuildRequestBody(c, info)
	if err != nil {
		return adaptor, recorder, billing, "", nil, err
	}
	resp, err := adaptor.DoRequest(c, info, reader)
	if err != nil {
		return adaptor, recorder, billing, "", nil, err
	}
	upstreamID, data, taskErr := adaptor.DoResponse(c, resp, info)
	if taskErr != nil {
		return adaptor, recorder, billing, "", nil, taskErr.Error
	}
	return adaptor, recorder, billing, upstreamID, data, nil
}

func TestModelAPISubmitBuildsTheMagi2Bodies(t *testing.T) {
	tests := []struct {
		name        string
		request     map[string]any
		wantPath    string
		wantBody    map[string]any
		wantUploads int
		wantSeconds float64
	}{
		{
			name: "text to video clamps the duration and maps ratio, sound and seed",
			request: map[string]any{"model": "rh-magi2-t2v", "prompt": "a red kite over the sea", "duration": 40, "seed": 7,
				"metadata": map[string]any{"ratio": "2:3", "generate_audio": false}},
			wantPath: "/openapi/v2/sand-ai/magi-2/text-to-video",
			wantBody: map[string]any{"prompt": "a red kite over the sea", "duration": 30.0, "aspectRatio": "3:4",
				"resolution": "1080p", "generateAudio": false, "seed": 7.0},
			wantSeconds: 30,
		},
		{
			name: "first and last frame are uploaded and sent as imageUrl / endImageUrl",
			request: map[string]any{"model": "rh-magi2-fl2v", "prompt": "she turns around", "duration": 6,
				"image": dataURL("image/png", "first"), "metadata": map[string]any{"ratio": "16:9", "last_frame_image": dataURL("image/jpeg", "last")}},
			wantPath: "/openapi/v2/sand-ai/magi-2/image-to-video",
			wantBody: map[string]any{"imageUrl": "https://rh.example/input/openapi/1-ksb-input.png", "endImageUrl": "https://rh.example/input/openapi/2-ksb-input.jpg",
				"prompt": "she turns around", "duration": 6.0, "aspectRatio": "16:9", "resolution": "1080p", "generateAudio": true},
			wantUploads: 2,
			wantSeconds: 6,
		},
		{
			name: "reference to video edits a source video sent alone with the prompt",
			request: map[string]any{"model": "rh-magi2-ref2v", "prompt": "make the jacket blue",
				"metadata": map[string]any{"reference_videos": []string{dataURL("video/mp4", "source")}}},
			wantPath: "/openapi/v2/sand-ai/magi-2/reference-to-video",
			wantBody: map[string]any{"prompt": "make the jacket blue", "videoUrls": []any{"https://rh.example/input/openapi/1-ksb-input.mp4"},
				"duration": 5.0, "resolution": "1080p", "generateAudio": true},
			wantUploads: 1,
			wantSeconds: 5,
		},
		{
			name: "reference to video passes http(s) links through and uploads data URLs",
			request: map[string]any{"model": "rh-magi2-ref2v", "prompt": "@image1 sings", "duration": 8,
				"metadata": map[string]any{"reference_images": []string{"https://cdn.example/girl.png", dataURL("image/png", "cat")},
					"reference_audios": []string{dataURL("audio/mpeg", "song")}}},
			wantPath: "/openapi/v2/sand-ai/magi-2/reference-to-video",
			wantBody: map[string]any{"prompt": "@image1 sings",
				"imageUrls": []any{"https://cdn.example/girl.png", "https://rh.example/input/openapi/1-ksb-input.png"},
				"audioUrls": []any{"https://rh.example/input/openapi/2-ksb-input.mp3"},
				"duration":  8.0, "resolution": "1080p", "generateAudio": true},
			wantUploads: 2,
			wantSeconds: 8,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			setupRegistryDB(t)
			seedMagi2Rows(t)
			fake := &fakeModelAPI{}
			server := httptest.NewServer(fake.handler(t))
			defer server.Close()

			_, recorder, billing, upstreamID, data, err := submitModelAPITask(t, server, tt.request)
			require.NoError(t, err)
			assert.Equal(t, map[string]float64{"seconds": tt.wantSeconds}, billing, "per-second billing uses the seconds sent")
			require.Len(t, fake.submitted, 1)
			assert.Equal(t, tt.wantPath, fake.submitted[0].path)
			assert.Equal(t, tt.wantBody, fake.submitted[0].body)
			assert.Len(t, fake.uploads, tt.wantUploads)
			assert.Equal(t, "api:2001|video|", upstreamID)
			assert.JSONEq(t, `{"rh_task_id":"2001","status":"queued","kind":"video"}`, string(data))
			assert.Contains(t, recorder.Body.String(), `"id":"task_public_magi"`)
			assert.NotContains(t, recorder.Body.String(), "2001", "the provider task ID is never exposed")
		})
	}
}

func TestModelAPIRejectsBadRequestsBeforeUploading(t *testing.T) {
	tests := []struct {
		name     string
		request  map[string]any
		wantText string
	}{
		{name: "reference model without any reference", request: map[string]any{"model": "rh-magi2-ref2v", "prompt": "a dance"},
			wantText: "at least one of: imageUrls, videoUrls, audioUrls"},
		{name: "text model given a picture", request: map[string]any{"model": "rh-magi2-t2v", "prompt": "a dance", "image": dataURL("image/png", "x")},
			wantText: "at most 0 image"},
		{name: "first frame model without its frame", request: map[string]any{"model": "rh-magi2-fl2v", "prompt": "a dance"},
			wantText: "image is required"},
		{name: "reference model with too many videos", request: map[string]any{"model": "rh-magi2-ref2v", "prompt": "a dance",
			"metadata": map[string]any{"reference_videos": []string{dataURL("video/mp4", "1"), dataURL("video/mp4", "2"), dataURL("video/mp4", "3"), dataURL("video/mp4", "4"), dataURL("video/mp4", "5"), dataURL("video/mp4", "6")}}},
			wantText: "at most 5 video"},
		{name: "prompt longer than the model takes", request: map[string]any{"model": "rh-magi2-t2v", "prompt": strings.Repeat("a", 15001)},
			wantText: "longer than 15000 characters"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			setupRegistryDB(t)
			seedMagi2Rows(t)
			fake := &fakeModelAPI{}
			server := httptest.NewServer(fake.handler(t))
			defer server.Close()

			_, _, _, _, _, err := submitModelAPITask(t, server, tt.request)
			require.Error(t, err)
			taskErr := service.TaskErrorWrapper(err, "build_request_failed", http.StatusInternalServerError)
			assert.Equal(t, http.StatusBadRequest, taskErr.StatusCode)
			assert.True(t, taskErr.LocalError)
			assert.Contains(t, taskErr.Message, tt.wantText)
			assert.Empty(t, fake.uploads, "nothing is uploaded for a request that cannot run")
			assert.Empty(t, fake.submitted)
		})
	}
}

func TestModelAPIMapsRunningHubErrors(t *testing.T) {
	tests := []struct {
		name         string
		uploadAnswer string
		submitStatus int
		submitAnswer string
		wantStatus   int
		wantLocal    bool
		wantText     string
	}{
		{name: "1014 key not Enterprise-Shared", submitAnswer: modelAPIAccessDenied,
			wantStatus: http.StatusServiceUnavailable, wantText: "Enterprise-Shared"},
		{name: "1014 with an HTTP error status", submitStatus: http.StatusForbidden, submitAnswer: modelAPIAccessDenied,
			wantStatus: http.StatusServiceUnavailable, wantText: "code 1014"},
		{name: "1007 validation", submitAnswer: `{"taskId":"","status":"","errorCode":"1007","errorMessage":"field 'prompt' is required, can not be empty","results":null}`,
			wantStatus: http.StatusBadRequest, wantLocal: true, wantText: "field 'prompt' is required"},
		{name: "unknown code", submitAnswer: `{"taskId":"","status":"","errorCode":"1999","errorMessage":"something broke"}`,
			wantStatus: http.StatusBadGateway, wantText: "something broke"},
		{name: "upload refused", uploadAnswer: `{"code":1014,"msg":"Access Denied","data":null}`,
			wantStatus: http.StatusServiceUnavailable, wantText: "Access Denied"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			setupRegistryDB(t)
			seedMagi2Rows(t)
			fake := &fakeModelAPI{uploadAnswer: tt.uploadAnswer, submitStatus: tt.submitStatus, submitAnswer: tt.submitAnswer}
			server := httptest.NewServer(fake.handler(t))
			defer server.Close()

			_, _, _, upstreamID, _, err := submitModelAPITask(t, server, map[string]any{"model": "rh-magi2-ref2v", "prompt": "a dance",
				"metadata": map[string]any{"reference_images": []string{dataURL("image/png", "girl")}}})
			require.Error(t, err)
			assert.Empty(t, upstreamID)
			taskErr := service.TaskErrorWrapper(err, "do_request_failed", http.StatusInternalServerError)
			assert.Equal(t, tt.wantStatus, taskErr.StatusCode)
			assert.Equal(t, tt.wantLocal, taskErr.LocalError)
			assert.Contains(t, taskErr.Message, tt.wantText)
		})
	}
}

func TestModelAPIPollingQueuedRunningSuccess(t *testing.T) {
	setupRegistryDB(t)
	fake := &fakeModelAPI{queries: []string{
		modelAPIQueued,
		`{"taskId":"2001","status":"RUNNING","errorCode":"","errorMessage":"","results":null}`,
		`{"taskId":"2001","status":"SUCCESS","errorCode":"","errorMessage":"","failedReason":{},` +
			`"results":[{"url":"https://cdn.example/cover.png","outputType":"png"},{"url":"https://cdn.example/magi.mp4","outputType":"mp4"}],` +
			`"usage":{"chargedPoint":730,"taskCostTime":"95"}}`,
	}}
	server := httptest.NewServer(fake.handler(t))
	defer server.Close()
	task := seedPollingTask(t, server.URL, 3000)
	task.PrivateData.UpstreamTaskID = "api:2001|video|"
	require.NoError(t, model.DB.Save(task).Error)
	adaptor := &TaskAdaptor{httpClient: server.Client()}

	task = pollOnce(t, adaptor, task)
	assert.Equal(t, model.TaskStatus(model.TaskStatusQueued), task.Status)
	task = pollOnce(t, adaptor, task)
	assert.Equal(t, model.TaskStatus(model.TaskStatusInProgress), task.Status)
	task = pollOnce(t, adaptor, task)
	assert.Equal(t, model.TaskStatus(model.TaskStatusSuccess), task.Status)
	assert.Equal(t, []any{"2001", "2001", "2001"}, fake.queried)
	assert.Equal(t, "https://cdn.example/magi.mp4", task.PrivateData.UpstreamResultURL, "the video wins over a cover picture")
	assert.Contains(t, string(task.Data), `"chargedPoint":730`, "RunningHub's usage stays in the task data")
	assert.NotContains(t, string(task.Data), "cdn.example", "upstream URL is only kept in private data")
	assert.Equal(t, 3000, task.Quota)
}

func TestModelAPIPollingFailures(t *testing.T) {
	tests := []struct {
		name       string
		answer     string
		wantReason string
	}{
		{name: "failed task", answer: `{"taskId":"2001","status":"FAILED","errorCode":"","errorMessage":"content moderation rejected the prompt","results":null}`,
			wantReason: "content moderation rejected the prompt"},
		{name: "failed task with a failedReason object", answer: `{"taskId":"2001","status":"failed","errorCode":"","errorMessage":"","failedReason":{"exception_message":"CUDA out of memory"}}`,
			wantReason: "CUDA out of memory"},
		{name: "unknown task", answer: `{"taskId":"","status":"","errorCode":"1004","errorMessage":"Task not found","results":null}`,
			wantReason: "code 1004"},
		{name: "success without a file", answer: `{"taskId":"2001","status":"SUCCESS","errorCode":"","results":[]}`,
			wantReason: "without a usable output file"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			setupRegistryDB(t)
			fake := &fakeModelAPI{queries: []string{tt.answer}}
			server := httptest.NewServer(fake.handler(t))
			defer server.Close()
			task := seedPollingTask(t, server.URL, 3000)
			task.PrivateData.UpstreamTaskID = "api:2001|video|"
			require.NoError(t, model.DB.Save(task).Error)

			task = pollOnce(t, &TaskAdaptor{httpClient: server.Client()}, task)
			assert.Equal(t, model.TaskStatus(model.TaskStatusFailure), task.Status)
			assert.Contains(t, task.FailReason, tt.wantReason)
			assert.Zero(t, task.Quota)
			var user model.User
			require.NoError(t, model.DB.First(&user, 1).Error)
			assert.Equal(t, 13000, user.Quota, "pre-consumed quota is refunded")
		})
	}
}

func TestModelAPIQueryErrorKeepsTheTaskPolling(t *testing.T) {
	fake := &fakeModelAPI{queries: []string{modelAPIAccessDenied}}
	server := httptest.NewServer(fake.handler(t))
	defer server.Close()
	_, err := (&TaskAdaptor{httpClient: server.Client()}).FetchTask(server.URL, "rh-key", map[string]any{"task_id": "api:2001|video|"}, "")
	require.Error(t, err, "a refused query is retried on the next poll, not a failed task")
	assert.Contains(t, err.Error(), "code 1014")
}

func TestModelAPITasksAreNotCancellable(t *testing.T) {
	err := (&TaskAdaptor{}).CancelTask(context.Background(), "http://unused", "rh-key", "api:2001|video|", "")
	assert.ErrorIs(t, err, channel.ErrTaskCancellationUnsupported)
}

func TestModelAPIRowIsNotRunAsAWorkflow(t *testing.T) {
	record := &model.MediaWorkflow{
		ModelName: "rh-magi2-t2v", WorkflowID: "sand-ai/magi-2/text-to-video",
		InputMapping: `{"inputs":[],"api":{"endpoint":"sand-ai/magi-2/text-to-video","params":[{"name":"prompt","role":"prompt"}]}}`,
	}
	workflow, err := WorkflowFromRecord(record)
	require.NoError(t, err)
	_, err = workflow.BuildTask(context.Background(), nil, Inputs{Prompt: "a cat"}, nil)
	require.Error(t, err, "the workflow endpoints (image sync path, admin test run) refuse model API rows")
	assert.Contains(t, err.Error(), "model API")
}
