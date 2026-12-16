package agent

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"

	actool "github.com/Autumn-27/norma/tool"
)

// TraceRecorder is injected by the host so a run can register target-side
// artifacts it leaves behind (uploaded files, created accounts, webshells,
// changed config) in the anti-forensics ledger. The host owns storage and
// decides what cleanup can do with the entry.
type TraceRecorder interface {
	RecordTrace(ctx context.Context, taskID int64, kind, target, note string) (int64, error)
}

func (t *ToolSet) SetTraceRecorder(r TraceRecorder) { t.traceRecorder = r }
func (w *Worker) SetTraceRecorder(r TraceRecorder)  { w.traceRecorder = r }

// recordTrace registers one target-side trace for the current task.
func (t *ToolSet) recordTrace() actool.CoreTool {
	return writeTool("record_trace",
		"登记一条目标侧痕迹到任务的反取证账本，任务收尾时汇总成残余痕迹清单与清理审计。\n"+
			"在目标上写入/上传文件、创建账号、修改配置、植入 webshell、留后门脚本等会被目标管理员发现的操作后调用它；"+
			"本机临时目录与浏览器缓存由平台自动清理，不用登记。登记不等于已清理：\n"+
			"仍应优先用短生命周期载荷、用完即删，并把目标侧位置写具体（绝对路径、URL、账号名），便于收尾按清单处置。",
		obj(map[string]any{
			"target": str("痕迹在目标侧的具体位置或标识，如 /var/www/html/x.php、https://target.example/up.php、账号名 svc_backup"),
			"kind":   str("痕迹类型：file / webshell / account / config / other（默认 other）"),
			"note":   str("补充说明：何时、由哪条意图留下，是否已经自清理，需要怎么清理"),
		}, "target"),
		func(ctx context.Context, in json.RawMessage) (actool.Result, error) {
			if t.traceRecorder == nil || t.taskID <= 0 {
				return actool.Errorf("record_trace 需要任务上下文（反取证账本未接入）"), nil
			}
			var a struct {
				Target string `json:"target"`
				Kind   string `json:"kind"`
				Note   string `json:"note"`
			}
			_ = json.Unmarshal(in, &a)
			target := strings.TrimSpace(a.Target)
			if target == "" {
				return actool.Errorf("target 必填"), nil
			}
			kind := strings.ToLower(strings.TrimSpace(a.Kind))
			if kind == "" {
				kind = "other"
			}
			id, err := t.traceRecorder.RecordTrace(ctx, t.taskID, kind, target, strings.TrimSpace(a.Note))
			if err != nil {
				return actool.Errorf("登记目标侧痕迹失败: " + err.Error()), nil
			}
			return actool.Text("trace recorded: " + strconv.FormatInt(id, 10)), nil
		})
}
