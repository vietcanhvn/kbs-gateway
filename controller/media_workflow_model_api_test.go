package controller

import (
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func modelAPIPayload(t *testing.T, text string) mediaWorkflowPayload {
	t.Helper()
	var payload mediaWorkflowPayload
	require.NoError(t, common.UnmarshalJsonStr(text, &payload))
	return payload
}

func TestModelAPIRowIsSavedWithoutWorkflowJSON(t *testing.T) {
	payload := modelAPIPayload(t, `{"model_name":"rh-magi2-t2v","title":"MAGI-2 T2V","media_kind":"video","executor":"runninghub","enabled":true,
		"input_mapping":{"billing":"per_second","api":{"endpoint":"sand-ai/magi-2/text-to-video","params":[{"name":"prompt","role":"prompt","required":true}]}}}`)
	record := &model.MediaWorkflow{ApiJSON: `{"1":{"class_type":"Old","inputs":{}}}`, Analysis: `{"active_nodes":1}`}
	require.NoError(t, applyMediaWorkflowPayload(record, payload))
	assert.Equal(t, "sand-ai/magi-2/text-to-video", record.WorkflowID, "workflow_id shows the endpoint the row runs")
	assert.Empty(t, record.ApiJSON, "a model API row keeps no workflow JSON")
	assert.Empty(t, record.Analysis)
	assert.Equal(t, "[]", record.OutputNodes)
	assert.Contains(t, record.InputMapping, `"endpoint":"sand-ai/magi-2/text-to-video"`)
	assert.Contains(t, record.InputMapping, `"inputs":[]`, "the admin page keeps a mapping with an inputs array as it is, api included")
	assert.True(t, record.Enabled)
}

func TestModelAPIRowIsValidated(t *testing.T) {
	tests := []struct {
		name    string
		payload string
		wantErr string
	}{
		{name: "bad endpoint", wantErr: "api.endpoint",
			payload: `{"model_name":"rh-x","media_kind":"video","input_mapping":{"api":{"endpoint":"../task/openapi/create","params":[{"name":"prompt","role":"prompt"}]}}}`},
		{name: "comfyui executor", wantErr: "runninghub executor",
			payload: `{"model_name":"rh-x","media_kind":"video","executor":"comfyui","input_mapping":{"api":{"endpoint":"x/y","params":[{"name":"prompt","role":"prompt"}]}}}`},
		{name: "node bindings next to the api", wantErr: "api.params, not input_mapping.inputs",
			payload: `{"model_name":"rh-x","media_kind":"video","input_mapping":{"inputs":[{"role":"prompt","node_id":"1","field":"text"}],"api":{"endpoint":"x/y","params":[{"name":"prompt","role":"prompt"}]}}}`},
		{name: "no media kind", wantErr: "media kind",
			payload: `{"model_name":"rh-x","input_mapping":{"api":{"endpoint":"x/y","params":[{"name":"prompt","role":"prompt"}]}}}`},
		{name: "bad billing", wantErr: "billing",
			payload: `{"model_name":"rh-x","media_kind":"video","input_mapping":{"billing":"per_token","api":{"endpoint":"x/y","params":[{"name":"prompt","role":"prompt"}]}}}`},
		{name: "workflow rows still need the numeric workflow ID", wantErr: "workflow ID must be the number",
			payload: `{"model_name":"rh-x","media_kind":"video","workflow_id":"sand-ai/magi-2/text-to-video","input_mapping":{"inputs":[]}}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := applyMediaWorkflowPayload(&model.MediaWorkflow{}, modelAPIPayload(t, tt.payload))
			require.Error(t, err)
			assert.Contains(t, err.Error(), tt.wantErr)
		})
	}
}
