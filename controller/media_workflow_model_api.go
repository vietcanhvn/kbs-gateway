package controller

import (
	"errors"
	"strings"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/pkg/mediaworkflow"
)

// applyModelAPIPayload stores a registry row that runs a RunningHub model API
// endpoint (input_mapping.api) instead of a workflow: there is no workflow
// JSON to fetch or analyze, and workflow_id mirrors the endpoint so the list
// shows what the row runs.
func applyModelAPIPayload(record *model.MediaWorkflow, payload mediaWorkflowPayload) error {
	mapping := *payload.InputMapping
	if record.Executor != model.MediaWorkflowExecutorRunningHub {
		return errors.New("a model API row needs the runninghub executor")
	}
	if len(mapping.Inputs) > 0 {
		return errors.New("a model API row binds its parameters in input_mapping.api.params, not input_mapping.inputs")
	}
	// The admin page swaps a mapping without an inputs array for an empty
	// one, which would drop the api object when the row is edited there.
	mapping.Inputs = []mediaworkflow.InputBinding{}
	if err := mapping.API.Validate(); err != nil {
		return err
	}
	if err := mapping.Validate(nil); err != nil {
		return err
	}
	record.MediaKind = strings.TrimSpace(payload.MediaKind)
	switch record.MediaKind {
	case mediaworkflow.KindImage, mediaworkflow.KindVideo, mediaworkflow.KindAudio:
	default:
		return errors.New("media kind must be image, video or audio")
	}
	mappingJSON, err := common.Marshal(mapping)
	if err != nil {
		return err
	}
	templateJSON, err := common.Marshal(payload.PromptTemplate)
	if err != nil {
		return err
	}
	record.WorkflowID = mapping.API.Endpoint
	record.ApiJSON, record.UiJSON, record.Analysis = "", "", ""
	record.InputMapping = string(mappingJSON)
	record.OutputNodes = "[]"
	record.PromptTemplate = string(templateJSON)
	record.Enabled = payload.Enabled
	return nil
}
