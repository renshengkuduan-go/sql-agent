package httpapi

import "net/http"

// Unwrap preserves ResponseController access to Flush for SSE responses.
type monitoredWriter struct {
	http.ResponseWriter
	status int
}

func (w *monitoredWriter) WriteHeader(status int) {
	if status >= 100 && status < 200 {
		w.ResponseWriter.WriteHeader(status)
		return
	}
	if w.status == 0 {
		w.status = status
		w.ResponseWriter.WriteHeader(status)
	}
}
func (w *monitoredWriter) Write(data []byte) (int, error) {
	if w.status == 0 {
		w.WriteHeader(http.StatusOK)
	}
	return w.ResponseWriter.Write(data)
}
func (w *monitoredWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }
