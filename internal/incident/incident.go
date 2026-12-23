// Package incident 定义排查的输入事件模型：一切 RCA 会话的起点。
package incident

import "time"

// Severity 事件严重级别。
type Severity string

// 事件严重级别常量。
const (
	SeverityLow    Severity = "low"
	SeverityMedium Severity = "medium"
	SeverityHigh   Severity = "high"
)

// TimeWindow 疑似故障时间窗。
type TimeWindow struct {
	From time.Time `json:"from"`
	To   time.Time `json:"to"`
}

// Incident 待排查事件。Signals 必须是已脱敏的告警/人工描述原文。
type Incident struct {
	ID       string     `json:"id"`
	Title    string     `json:"title"`
	Severity Severity   `json:"severity"`
	Service  string     `json:"service"`
	Window   TimeWindow `json:"window"`
	Signals  []string   `json:"signals"`
}
