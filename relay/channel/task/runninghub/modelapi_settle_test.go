package runninghub

import (
	"encoding/json"
	"net/http/httptest"
	"os"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/pkg/mediaworkflow"
	"github.com/QuantumNous/new-api/service"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var _ service.UpstreamCostSettler = (*TaskAdaptor)(nil)

func TestHappyWanRowsAreValidModelAPIRows(t *testing.T) {
	raw, err := os.ReadFile("testdata/happywan_model_api_rows.json")
	require.NoError(t, err)
	var rows []struct {
		ModelName    string                     `json:"model_name"`
		WorkflowID   string                     `json:"workflow_id"`
		InputMapping mediaworkflow.InputMapping `json:"input_mapping"`
	}
	require.NoError(t, common.Unmarshal(raw, &rows))
	require.Len(t, rows, 6)
	for _, row := range rows {
		require.NotNil(t, row.InputMapping.API, row.ModelName)
		assert.NoError(t, row.InputMapping.API.Validate(), row.ModelName)
		assert.NoError(t, row.InputMapping.Validate(nil), row.ModelName)
		assert.Equal(t, row.WorkflowID, row.InputMapping.API.Endpoint, row.ModelName)
		assert.Equal(t, 1.3333, row.InputMapping.SettleMarkup, row.ModelName)
		assert.Equal(t, "per_second", row.InputMapping.Billing, row.ModelName)
	}
}

func TestModelAPISubmitBuildsTheHappyWanBodies(t *testing.T) {
	tests := []struct {
		name        string
		request     map[string]any
		wantPath    string
		wantBody    map[string]any
		wantBilling map[string]float64
	}{
		{
			name: "text to video sends the duration as text and bills the 1080p tier",
			request: map[string]any{"model": "rh-happywan-std-t2v", "prompt": "a red kite over the sea", "duration": 10,
				"metadata": map[string]any{"resolution": "1080p", "generate_audio": false}},
			wantPath: "/openapi/v2/alibaba/happywan-standard/text-to-video",
			wantBody: map[string]any{"prompt": "a red kite over the sea", "resolution": "1080p", "aspectRatio": "16:9", "duration": "10",
				"audio": false, "returnLastFrame": false, "outputFormat": "mp4", "watermark": false},
			wantBilling: map[string]float64{"seconds": 10, "resolution": 4.167},
		},
		{
			name: "reference to video takes pictures, a video and the reference task type",
			request: map[string]any{"model": "rh-happywan-prime-ref2v", "prompt": "@image1 walks in @video1", "duration": 60,
				"metadata": map[string]any{"resolution": "720p", "ratio": "9:16",
					"reference_images": []string{"https://cdn.example/a.png", "https://cdn.example/b.png"},
					"reference_videos": []string{"https://cdn.example/walk.mp4"}}},
			wantPath: "/openapi/v2/alibaba/happywan-prime/reference-to-video",
			wantBody: map[string]any{"prompt": "@image1 walks in @video1",
				"imageUrls": []any{"https://cdn.example/a.png", "https://cdn.example/b.png"}, "videoUrls": []any{"https://cdn.example/walk.mp4"},
				"referenceTaskType": "reference", "resolution": "720p", "aspectRatio": "9:16", "duration": "45",
				"audio": true, "returnLastFrame": false, "outputFormat": "mp4", "watermark": false},
			wantBilling: map[string]float64{"seconds": 45, "resolution": 2.054},
		},
		{
			name: "first and last frame at 480p (base price, no resolution ratio)",
			request: map[string]any{"model": "rh-happywan-std-i2v", "prompt": "she turns around", "duration": 6,
				"image": "https://cdn.example/first.png", "metadata": map[string]any{"resolution": "480p", "last_frame_image": "https://cdn.example/last.png"}},
			wantPath: "/openapi/v2/alibaba/happywan-standard/image-to-video",
			wantBody: map[string]any{"prompt": "she turns around", "firstFrameUrl": "https://cdn.example/first.png", "lastFrameUrl": "https://cdn.example/last.png",
				"resolution": "480p", "duration": "6", "audio": true, "returnLastFrame": false, "outputFormat": "mp4", "watermark": false},
			wantBilling: map[string]float64{"seconds": 6},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			setupRegistryDB(t)
			seedHappyWanRows(t)
			fake := &fakeModelAPI{}
			server := httptest.NewServer(fake.handler(t))
			defer server.Close()

			_, _, billing, upstreamID, _, err := submitModelAPITask(t, server, tt.request)
			require.NoError(t, err)
			assert.Equal(t, tt.wantBilling, billing)
			require.Len(t, fake.submitted, 1)
			assert.Equal(t, tt.wantPath, fake.submitted[0].path)
			assert.Equal(t, tt.wantBody, fake.submitted[0].body)
			assert.Equal(t, "api:2001|video|", upstreamID)
		})
	}
}

// settleTask is a finished model API task as the poller leaves it.
func settleTask(modelName string, quota int, groupRatio float64, data string) *model.Task {
	return &model.Task{
		TaskID:     "task_settle",
		Quota:      quota,
		Properties: model.Properties{UpstreamModelName: modelName, OriginModelName: modelName},
		PrivateData: model.TaskPrivateData{
			UpstreamTaskID: "api:2001|video|",
			BillingContext: &model.TaskBillingContext{ModelPrice: 0.08, GroupRatio: groupRatio, OriginModelName: modelName, PerCallBilling: true},
		},
		Data: json.RawMessage(data),
	}
}

func TestModelAPISettlesFromTheReportedCost(t *testing.T) {
	setupRegistryDB(t)
	seedHappyWanRows(t)
	seedMagi2Rows(t)
	adaptor := &TaskAdaptor{}
	const usage = `{"kind":"video","rh_task_id":"2001","status":"succeeded","usage":{"consumeCoins":null,"consumeMoney":null,"taskCostTime":"0","thirdPartyConsumeMoney":"1.152"}}`

	tests := []struct {
		name    string
		task    *model.Task
		settles bool
		want    int
	}{
		{"reported cost x markup x quota per unit", settleTask("rh-happywan-std-ref2v", 600000, 1, usage), true, 767981},
		{"the group ratio applies", settleTask("rh-happywan-std-ref2v", 600000, 0.5, usage), true, 383990},
		{"consumeMoney when there is no third-party cost", settleTask("rh-happywan-prime-t2v", 600000, 1,
			`{"usage":{"consumeMoney":0.9,"thirdPartyConsumeMoney":null}}`), true, 599985},
		{"third-party cost of 0 falls back to consumeMoney", settleTask("rh-happywan-prime-t2v", 600000, 1,
			`{"usage":{"consumeMoney":"0.9","thirdPartyConsumeMoney":"0"}}`), true, 599985},
		{"never above 3x the pre-charge", settleTask("rh-happywan-std-ref2v", 100000, 1, usage), true, 300000},
		{"no usage keeps the pre-charge", settleTask("rh-happywan-std-ref2v", 600000, 1, `{"status":"succeeded","usage":null}`), true, 0},
		{"unreadable cost keeps the pre-charge", settleTask("rh-happywan-std-ref2v", 600000, 1, `{"usage":{"thirdPartyConsumeMoney":"n/a"}}`), true, 0},
		{"a row without settle_markup (MAGI-2) keeps the pre-charge", settleTask("rh-magi2-ref2v", 768000, 1, usage), false, 0},
		{"an unknown model keeps the pre-charge", settleTask("rh-nope", 600000, 1, usage), false, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.settles, adaptor.SettlesFromUpstreamCost(tt.task))
			assert.Equal(t, tt.want, adaptor.AdjustBillingOnComplete(tt.task, nil))
		})
	}

	workflowTask := settleTask("rh-happywan-std-ref2v", 600000, 1, usage)
	workflowTask.PrivateData.UpstreamTaskID = "2001|video|"
	assert.False(t, adaptor.SettlesFromUpstreamCost(workflowTask), "a workflow task is never settled this way")
	assert.Zero(t, adaptor.AdjustBillingOnComplete(workflowTask, nil))
}
