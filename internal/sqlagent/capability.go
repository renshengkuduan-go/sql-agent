package sqlagent

import "regexp"

var futurePeriod = regexp.MustCompile(`明天|未来|明年|下个月|下月|预测`)
var promisedCertainty = regexp.MustCompile(`保证(?:[^金]|$)|百分之百|100[%％]|绝对准确`)
var uncertainOutcome = regexp.MustCompile(`是否|会不会|准时|违约|实际结果|收入|发生`)

// A read-only factual SQL service cannot guarantee a future real-world event.
// This does not block queries for stored schedules or stored forecast values.
func unverifiableFutureRequest(question string) bool {
	return futurePeriod.MatchString(question) && promisedCertainty.MatchString(question) && uncertainOutcome.MatchString(question)
}
