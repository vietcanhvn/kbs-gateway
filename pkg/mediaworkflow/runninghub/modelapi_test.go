package runninghub

import (
	"context"
	"errors"
	"io"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestUploadModelMediaReturnsTheDownloadURL(t *testing.T) {
	client := newTestServer(t, func(path string, _ map[string]any, r *http.Request) string {
		require.Equal(t, "/openapi/v2/media/upload/binary", path)
		require.NoError(t, r.ParseMultipartForm(1<<20))
		assert.Empty(t, r.FormValue("apiKey"), "the model API takes the key as a Bearer header only")
		file, header, err := r.FormFile("file")
		require.NoError(t, err)
		data, _ := io.ReadAll(file)
		assert.Equal(t, "ksb-input.png", header.Filename)
		assert.Equal(t, "png-bytes", string(data))
		return `{"code":0,"msg":"success","data":{"type":"image","download_url":"https://rh-images.example/input/openapi/abc.png","fileName":"openapi/abc.png","size":"176"}}`
	})
	url, err := client.UploadModelMedia(context.Background(), "ksb-input.png", []byte("png-bytes"))
	require.NoError(t, err)
	assert.Equal(t, "https://rh-images.example/input/openapi/abc.png", url)
}

func TestUploadModelMediaReportsRefusals(t *testing.T) {
	client := newTestServer(t, func(string, map[string]any, *http.Request) string {
		return `{"taskId":"","status":"","errorCode":"1014","errorMessage":"Access Denied: Standard Model API is restricted to Enterprise-Shared API Keys only."}`
	})
	_, err := client.UploadModelMedia(context.Background(), "a.png", []byte("x"))
	var apiErr *ModelAPIError
	require.True(t, errors.As(err, &apiErr))
	assert.Equal(t, ModelAPICodeAccessDenied, apiErr.Code)
	assert.Contains(t, apiErr.Error(), "Enterprise-Shared")
}

func TestQueryModelTaskSendsTheTaskID(t *testing.T) {
	client := newTestServer(t, func(path string, body map[string]any, _ *http.Request) string {
		require.Equal(t, "/openapi/v2/query", path)
		assert.Equal(t, map[string]any{"taskId": "1993000000000000001"}, body, "only the task ID; the key goes in the header")
		return `{"taskId":"1993000000000000001","status":"RUNNING","errorCode":"","errorMessage":"","results":null}`
	})
	task, err := client.QueryModelTask(context.Background(), "1993000000000000001")
	require.NoError(t, err)
	assert.Equal(t, "1993000000000000001", task.TaskID)
	assert.Equal(t, StatusRunning, task.State)
}

func TestParseModelTask(t *testing.T) {
	tests := []struct {
		name string
		body string
		want ModelTask
	}{
		{
			name: "access denied as seen on 26/11",
			body: `{"taskId":"","status":"","errorCode":"1014","errorMessage":"Access Denied: Standard Model API is restricted to Enterprise-Shared API Keys only.|访问被拒绝","results":null,"clientId":"","promptTips":"","failedReason":{},"usage":null,"parentTaskId":null,"taskUsageList":null}`,
			want: ModelTask{State: StatusQueued, ErrorCode: "1014", ErrorMessage: "Access Denied: Standard Model API is restricted to Enterprise-Shared API Keys only.|访问被拒绝"},
		},
		{
			name: "queued with a numeric task ID",
			body: `{"taskId":1993000000000000001,"status":"QUEUED","errorCode":""}`,
			want: ModelTask{TaskID: "1993000000000000001", State: StatusQueued},
		},
		{
			name: "status words are read case-insensitively; unknown ones count as queued",
			body: `{"taskId":"7","status":"pending"}`,
			want: ModelTask{TaskID: "7", State: StatusQueued},
		},
		{
			name: "success with results and usage",
			body: `{"taskId":"7","status":"success","errorCode":"","results":[{"url":"https://cdn.example/a.mp4","outputType":"mp4"}],"usage":{"chargedPoint":730}}`,
			want: ModelTask{TaskID: "7", State: StatusSuccess, Outputs: []ModelOutput{{URL: "https://cdn.example/a.mp4", Type: "mp4"}}, Usage: []byte(`{"chargedPoint":730}`)},
		},
		{
			name: "results under other keys, nested or as plain links",
			body: `{"taskId":"7","status":"SUCCESS","results":[{"fileUrl":"https://cdn.example/b.mp4","fileType":"mp4"},{"data":{"video":{"src":"https://cdn.example/c.mp4"}}},"https://cdn.example/d.png",{"note":"no file"}]}`,
			want: ModelTask{TaskID: "7", State: StatusSuccess, Outputs: []ModelOutput{
				{URL: "https://cdn.example/b.mp4", Type: "mp4"}, {URL: "https://cdn.example/c.mp4"}, {URL: "https://cdn.example/d.png"},
			}},
		},
		{
			name: "failed with a failedReason object",
			body: `{"taskId":"7","status":"FAILED","errorCode":"","errorMessage":"","failedReason":{"node_name":"MAGI","exception_message":"CUDA out of memory"}}`,
			want: ModelTask{TaskID: "7", State: StatusFailed, FailedReason: "CUDA out of memory"},
		},
		{
			name: "failed with a failedReason text",
			body: `{"taskId":"7","status":"FAILED","failedReason":"prompt rejected"}`,
			want: ModelTask{TaskID: "7", State: StatusFailed, FailedReason: "prompt rejected"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			task, ok := ParseModelTask([]byte(tt.body))
			require.True(t, ok)
			assert.Equal(t, tt.want, *task)
		})
	}

	_, ok := ParseModelTask([]byte(`{"code":0,"msg":"success","data":"QUEUED"}`))
	assert.False(t, ok, "a workflow API envelope is not a model task")
	_, ok = ParseModelTask([]byte(`<html>bad gateway</html>`))
	assert.False(t, ok)
}
