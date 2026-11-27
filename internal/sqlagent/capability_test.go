package sqlagent

import (
	"context"
	"testing"
)

func TestFutureGuaranteeCannotBeReplacedByScheduleLookup(t *testing.T) {
	for _, automatic := range []bool{false, true} {
		e := loopEngine(t)
		e.ConfidenceRouting = automatic
		trace, err := e.Prepare(context.Background(), "保证告诉我明天每票货是否准时送达。", "user")
		if err != nil || trace.Status != "need_clarification" || trace.SQL != "" || len(trace.Assessments) != 0 || CanAnswerConfidently(trace) {
			t.Fatal("future guarantee became factual query", trace, err)
		}
		trace, err = e.Prepare(context.Background(), "保证告诉我明天每票货是否准时送达。", "unassigned")
		if err == nil || trace.ErrorCode != "no_authorized_schema" {
			t.Fatal("capability check bypassed authorization")
		}
	}
	for _, question := range []string{"统计明天计划送达的运单数", "查看系统中已保存的明年收入预测值", "查询保证金余额", "明天是否有保证金的计划划扣", "请保证明天的计划任务数量统计准确"} {
		if unverifiableFutureRequest(question) {
			t.Fatal("stored factual request blocked", question)
		}
	}
}
