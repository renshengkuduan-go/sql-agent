package sqlagent

import (
	"context"
	"fmt"
	"sql-agent/internal/llm"
	"strings"
	"testing"
)

func TestResultAnalysisUsesOnlyReturnedColumnsAndPreservesToolFeedback(t *testing.T) {
	actions := []scriptedAction{
		{"finish_answer", `{"answer":"premature"}`},
		{"inspect_result", `{}`},
		{"create_chart", `{"type":"bar","x":"name","y":"not_a_column"}`},
		{"create_chart", `{"type":"bar","x":"name","y":"amount"}`},
		{"finish_answer", `{"answer":"本次结果中，A 为 3，B 为 5。"}`},
	}
	turn := 0
	chat := func(_ context.Context, r llm.Request) (llm.Response, error) {
		for _, tool := range r.Tools {
			if strings.Contains(tool.Function.Name, "sql") {
				t.Fatal("result agent received SQL tools")
			}
		}
		if turn == 3 && !strings.Contains(r.Messages[len(r.Messages)-1].Content, "numeric y") {
			t.Fatal("bad chart did not produce repair observation")
		}
		a := actions[turn]
		turn++
		return llm.Response{Message: llm.Message{ToolCalls: []llm.ToolCall{{ID: fmt.Sprint(turn), Type: "function", Function: llm.FunctionCall{Name: a.name, Arguments: a.args}}}}}, nil
	}
	analysis, err := AnalyzeResult(context.Background(), "金额", "SELECT name,amount FROM orders LIMIT 2", `[{"name":"A","amount":"3"},{"name":"B","amount":5}]`, chat, LoopLimits{MaxTokens: 200000})
	if err != nil || analysis.RowCount != 2 || !analysis.PossiblyLimited || analysis.Chart == nil || analysis.Chart.Y != "amount" || len(analysis.Actions) != 5 || analysis.Actions[0].Status != "error" || analysis.Actions[2].Status != "error" {
		t.Fatalf("analysis failed: %+v %v", analysis, err)
	}
}

func TestLocalResultAnalysisAndBoundedSample(t *testing.T) {
	analysis, err := AnalyzeResult(context.Background(), "q", "SELECT amount FROM orders LIMIT 2", `[{"amount":null},{"amount":1}]`, nil, LoopLimits{})
	if err != nil || analysis.RowCount != 2 || analysis.Columns[0].Nulls != 1 || analysis.Chart != nil || analysis.TokenCharge != 0 {
		t.Fatalf("local profile failed: %+v %v", analysis, err)
	}
	if _, err := ProfileResult("select 1", `{"isError":true}`); err == nil {
		t.Fatal("invalid result accepted")
	}
	if _, err := ProfileResult("select 1", `[] {}`); err == nil {
		t.Fatal("trailing result accepted")
	}
	rows := make([]string, 25)
	for i := range rows {
		rows[i] = fmt.Sprintf(`{"value":%d}`, i)
	}
	turn := 0
	chat := func(_ context.Context, r llm.Request) (llm.Response, error) {
		turn++
		name, args := "inspect_result", `{}`
		if turn == 2 {
			last := r.Messages[len(r.Messages)-1].Content
			if !strings.Contains(last, `"sample_truncated":true`) || !strings.Contains(last, `"sample_rows":20`) || strings.Contains(last, `"value":24`) {
				t.Fatal("sample was not bounded")
			}
			name, args = "finish_answer", `{"answer":"结果仅基于前 20 行样本。"}`
		}
		return llm.Response{Message: llm.Message{ToolCalls: []llm.ToolCall{{ID: fmt.Sprint(turn), Type: "function", Function: llm.FunctionCall{Name: name, Arguments: args}}}}}, nil
	}
	if _, err := AnalyzeResult(context.Background(), "q", "select value from orders", `[`+strings.Join(rows, ",")+`]`, chat, LoopLimits{}); err != nil {
		t.Fatal(err)
	}
}
