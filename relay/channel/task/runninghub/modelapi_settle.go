package runninghub

// Settling a model API task from the cost RunningHub reports. A row opts in
// with input_mapping.settle_markup: the pre-charge (model price x seconds x
// resolution_prices) is only the estimate, and on completion the task costs
// what RunningHub billed for it times the markup. That covers what the
// estimate cannot see, such as reference video seconds HappyWan bills as
// input. Rows without settle_markup keep their pre-charge, as before.

import (
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"strings"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
)

// modelAPIMaxSettleFactor caps a settlement at this many times the
// pre-charge, so a misread usage cannot drain a wallet.
const modelAPIMaxSettleFactor = 3

// taskModelName is the model the task ran: the upstream name the row is
// registered under, else the name the client asked for.
func taskModelName(task *model.Task) string {
	if name := strings.TrimSpace(task.Properties.UpstreamModelName); name != "" {
		return name
	}
	if bc := task.PrivateData.BillingContext; bc != nil && strings.TrimSpace(bc.OriginModelName) != "" {
		return strings.TrimSpace(bc.OriginModelName)
	}
	return strings.TrimSpace(task.Properties.OriginModelName)
}

// modelAPISettleMarkup is the settle_markup of the model API row a task ran,
// when it has one.
func modelAPISettleMarkup(task *model.Task) (float64, bool) {
	if task == nil || !strings.HasPrefix(task.GetUpstreamTaskID(), modelAPITaskPrefix) {
		return 0, false
	}
	workflow, err := LoadWorkflow(taskModelName(task))
	if err != nil || workflow.Mapping.API == nil || !(workflow.Mapping.SettleMarkup > 0) {
		return 0, false
	}
	return workflow.Mapping.SettleMarkup, true
}

// SettlesFromUpstreamCost (service.UpstreamCostSettler): model API tasks of a
// row with settle_markup are settled although their model price is fixed.
func (a *TaskAdaptor) SettlesFromUpstreamCost(task *model.Task) bool {
	_, ok := modelAPISettleMarkup(task)
	return ok
}

// AdjustBillingOnComplete settles a model API task of a settle_markup row:
// round(reported cost x markup x QuotaPerUnit x group ratio), at most
// modelAPIMaxSettleFactor times the pre-charge. 0 (keep the pre-charge) for
// any other task, or when the cost is missing or unreadable.
func (a *TaskAdaptor) AdjustBillingOnComplete(task *model.Task, _ *relaycommon.TaskInfo) int {
	markup, ok := modelAPISettleMarkup(task)
	if !ok {
		return 0
	}
	bc := task.PrivateData.BillingContext
	if bc == nil || !(bc.GroupRatio > 0) || task.Quota <= 0 {
		return 0
	}
	cost, ok := modelAPIReportedCost(task.Data)
	if !ok {
		return 0
	}
	quota := int(math.Round(cost * markup * common.QuotaPerUnit * bc.GroupRatio))
	if quota <= 0 {
		return 0
	}
	if limit := task.Quota * modelAPIMaxSettleFactor; quota > limit {
		common.SysLog(fmt.Sprintf("runninghub model API task %s: reported cost $%g x %g gives quota %d, above %dx the pre-charge %d; settling at %d",
			task.TaskID, cost, markup, quota, modelAPIMaxSettleFactor, task.Quota, limit))
		return limit
	}
	return quota
}

// modelAPIReportedCost reads the USD cost RunningHub reported in the stored
// poll result: usage.thirdPartyConsumeMoney, else usage.consumeMoney (values
// come as text, numbers or null).
func modelAPIReportedCost(data []byte) (float64, bool) {
	var stored struct {
		Usage map[string]any `json:"usage"`
	}
	if len(data) == 0 || common.Unmarshal(data, &stored) != nil || stored.Usage == nil {
		return 0, false
	}
	for _, key := range []string{"thirdPartyConsumeMoney", "consumeMoney"} {
		if cost, ok := usageMoney(stored.Usage[key]); ok && cost > 0 {
			return cost, true
		}
	}
	return 0, false
}

func usageMoney(value any) (float64, bool) {
	var number float64
	switch v := value.(type) {
	case float64:
		number = v
	case json.Number:
		parsed, err := v.Float64()
		if err != nil {
			return 0, false
		}
		number = parsed
	case string:
		parsed, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
		if err != nil {
			return 0, false
		}
		number = parsed
	default:
		return 0, false
	}
	if math.IsNaN(number) || math.IsInf(number, 0) {
		return 0, false
	}
	return number, true
}
