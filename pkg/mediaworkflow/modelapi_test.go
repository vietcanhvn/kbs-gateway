package mediaworkflow

import (
	"errors"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func parseModelAPI(t *testing.T, text string) *ModelAPI {
	t.Helper()
	var api ModelAPI
	require.NoError(t, common.UnmarshalJsonStr(text, &api))
	return &api
}

func TestModelAPIValidate(t *testing.T) {
	tests := []struct {
		name    string
		api     string
		wantErr string
	}{
		{name: "valid", api: `{"endpoint":"sand-ai/magi-2/reference-to-video","params":[{"name":"prompt","role":"prompt","max_length":15000},{"name":"videoUrls","role":"video","list":true,"max_items":5},{"name":"duration","role":"duration","min":4,"max":30,"default":5}],"required_any":["videoUrls"]}`},
		{name: "path escape", api: `{"endpoint":"../task/openapi/create","params":[{"name":"prompt","role":"prompt"}]}`, wantErr: "api.endpoint"},
		{name: "absolute path", api: `{"endpoint":"/sand-ai/magi-2","params":[{"name":"prompt","role":"prompt"}]}`, wantErr: "api.endpoint"},
		{name: "endpoint longer than the workflow_id column", api: `{"endpoint":"a/abcdefghijklmnopqrstuvwxyzabcdefghijklmnopqrstuvwxyzabcdefghijklmn","params":[{"name":"prompt","role":"prompt"}]}`, wantErr: "at most 64"},
		{name: "unknown role", api: `{"endpoint":"x/y","params":[{"name":"fps","role":"fps"}]}`, wantErr: "unknown role"},
		{name: "parameter twice", api: `{"endpoint":"x/y","params":[{"name":"prompt","role":"prompt"},{"name":"prompt","role":"negative_prompt"}]}`, wantErr: "listed twice"},
		{name: "list without a limit", api: `{"endpoint":"x/y","params":[{"name":"imageUrls","role":"image","list":true}]}`, wantErr: "needs max_items"},
		{name: "list of a non-media role", api: `{"endpoint":"x/y","params":[{"name":"prompts","role":"prompt","list":true,"max_items":2}]}`, wantErr: "list is for image"},
		{name: "text duration default", api: `{"endpoint":"x/y","params":[{"name":"duration","role":"duration","default":"five"}]}`, wantErr: "must be a number"},
		{name: "required_any names a missing parameter", api: `{"endpoint":"x/y","params":[{"name":"prompt","role":"prompt"}],"required_any":["videoUrls"]}`, wantErr: "not a parameter"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := parseModelAPI(t, tt.api).Validate()
			if tt.wantErr == "" {
				assert.NoError(t, err)
				return
			}
			require.Error(t, err)
			assert.Contains(t, err.Error(), tt.wantErr)
		})
	}
}

func TestModelAPIBuildBodyChecksTheWholeRequestBeforeResolvingMedia(t *testing.T) {
	api := parseModelAPI(t, `{"endpoint":"x/ref","params":[
		{"name":"prompt","role":"prompt","required":true,"max_length":10},
		{"name":"imageUrls","role":"image","list":true,"max_items":2},
		{"name":"videoUrls","role":"video","list":true,"max_items":1}
	],"required_any":["imageUrls","videoUrls"]}`)
	resolved := 0
	resolve := func(kind, item string) (string, error) {
		resolved++
		return "https://up/" + kind + "/" + item, nil
	}
	tests := []struct {
		name    string
		req     MediaRequest
		wantErr string
	}{
		{name: "no reference", req: MediaRequest{Prompt: "dance"}, wantErr: "at least one of: imageUrls, videoUrls"},
		{name: "prompt too long", req: MediaRequest{Prompt: "dance dance dance", Images: []string{"a"}}, wantErr: "longer than 10 characters"},
		{name: "too many videos", req: MediaRequest{Prompt: "dance", Videos: []string{"a", "b"}}, wantErr: "at most 1 video"},
		{name: "no prompt", req: MediaRequest{Images: []string{"a"}}, wantErr: "prompt is required"},
		{name: "last frame the model has no slot for", req: MediaRequest{Prompt: "dance", Images: []string{"a"}, LastFrame: "z"}, wantErr: "no last-frame input"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := api.BuildBody(APIRequest{MediaRequest: tt.req}, resolve)
			var requestErr *RequestError
			require.True(t, errors.As(err, &requestErr), "a client mistake is a 400: %v", err)
			assert.Contains(t, err.Error(), tt.wantErr)
		})
	}
	assert.Zero(t, resolved, "nothing is uploaded for a request that cannot run")

	body, err := api.BuildBody(APIRequest{MediaRequest: MediaRequest{Prompt: "dance", Videos: []string{"v1"}}}, resolve)
	require.NoError(t, err)
	assert.Equal(t, map[string]any{"prompt": "dance", "videoUrls": []string{"https://up/video/v1"}}, body)
}

func TestModelAPIResolutionParameter(t *testing.T) {
	api := parseModelAPI(t, `{"endpoint":"x/y","params":[{"name":"resolution","role":"resolution","default":"720p","enum":{"720p":"720p","1080p":"1080p"}}]}`)
	assert.Equal(t, "1080p", api.SentResolution("1080P"))
	assert.Equal(t, "720p", api.SentResolution("4k"), "a tier the model does not offer falls back to the default")
	assert.Equal(t, "720p", api.SentResolution(""))
	assert.Equal(t, "", parseModelAPI(t, `{"endpoint":"x/y","params":[{"name":"resolution","role":"fixed","value":"1080p"}]}`).SentResolution("720p"),
		"a fixed resolution is not a tier the request picks")
}

func TestModelAPIStringParameterSendsNumbersAsText(t *testing.T) {
	api := parseModelAPI(t, `{"endpoint":"alibaba/happywan-standard/text-to-video","params":[
		{"name":"prompt","role":"prompt","required":true},
		{"name":"duration","role":"duration","required":true,"min":2,"max":45,"default":5,"string":true},
		{"name":"seed","role":"seed","string":true},
		{"name":"steps","role":"fixed","value":30,"string":true}]}`)
	require.NoError(t, api.Validate())
	resolve := func(_, item string) (string, error) { return item, nil }

	body, err := api.BuildBody(APIRequest{MediaRequest: MediaRequest{Prompt: "a kite", Duration: 10, Seed: 7}}, resolve)
	require.NoError(t, err)
	assert.Equal(t, map[string]any{"prompt": "a kite", "duration": "10", "seed": "7", "steps": "30"}, body)

	body, err = api.BuildBody(APIRequest{MediaRequest: MediaRequest{Prompt: "a kite", Duration: 90}}, resolve)
	require.NoError(t, err)
	assert.Equal(t, "45", body["duration"], "clamped to max, then written as text")

	body, err = api.BuildBody(APIRequest{MediaRequest: MediaRequest{Prompt: "a kite"}}, resolve)
	require.NoError(t, err)
	assert.Equal(t, "5", body["duration"], "a numeric default is sent as text too")
	assert.Equal(t, float64(5), api.DefaultSeconds(), "billing still reads the default as a number")

	withTextDefault := parseModelAPI(t, `{"endpoint":"x/y","params":[{"name":"duration","role":"duration","default":"6","string":true}]}`)
	require.NoError(t, withTextDefault.Validate())
	assert.Equal(t, float64(6), withTextDefault.DefaultSeconds())
	body, err = withTextDefault.BuildBody(APIRequest{}, resolve)
	require.NoError(t, err)
	assert.Equal(t, "6", body["duration"])

	plain := parseModelAPI(t, `{"endpoint":"x/y","params":[{"name":"duration","role":"duration","default":5}]}`)
	body, err = plain.BuildBody(APIRequest{MediaRequest: MediaRequest{Duration: 10}}, resolve)
	require.NoError(t, err)
	assert.Equal(t, int64(10), body["duration"], "without string the number is sent as before")

	err = parseModelAPI(t, `{"endpoint":"x/y","params":[{"name":"imageUrl","role":"image","string":true}]}`).Validate()
	assert.ErrorContains(t, err, "string is for numbers")
}

func TestInputMappingSettleMarkup(t *testing.T) {
	api := parseModelAPI(t, `{"endpoint":"x/y","params":[{"name":"prompt","role":"prompt"}]}`)
	assert.NoError(t, InputMapping{API: api, SettleMarkup: 1.333}.Validate(nil))
	assert.NoError(t, InputMapping{API: api}.Validate(nil))
	assert.ErrorContains(t, InputMapping{API: api, SettleMarkup: -1}.Validate(nil), "settle_markup must be")
	assert.ErrorContains(t, InputMapping{SettleMarkup: 1.333}.Validate(nil), "settle_markup is for model API rows")
}
