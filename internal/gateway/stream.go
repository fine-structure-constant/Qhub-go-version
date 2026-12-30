package gateway

import (
	"errors"
	"io"
	"mime"
	"net/http"
	"strings"
	"time"
)

func relay(w http.ResponseWriter, response *http.Response) error {
	copyResponseHeaders(w.Header(), response.Header)
	w.Header().Set("Cache-Control", "no-store")
	mediaType, _, _ := mime.ParseMediaType(response.Header.Get("Content-Type"))
	isSSE := mediaType == "text/event-stream"
	controller := http.NewResponseController(w)
	defer controller.SetWriteDeadline(time.Time{})
	w.WriteHeader(response.StatusCode)
	if isSSE {
		_ = controller.SetWriteDeadline(time.Now().Add(20 * time.Second))
		if err := controller.Flush(); err != nil && !errors.Is(err, http.ErrNotSupported) {
			return err
		}
	}
	buffer := make([]byte, 16*1024)
	for {
		n, err := response.Body.Read(buffer)
		if n > 0 {
			_ = controller.SetWriteDeadline(time.Now().Add(20 * time.Second))
			if _, writeErr := w.Write(buffer[:n]); writeErr != nil {
				return writeErr
			}
			if isSSE {
				if flushErr := controller.Flush(); flushErr != nil && !errors.Is(flushErr, http.ErrNotSupported) {
					return flushErr
				}
			}
		}
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
	}
}

func copyResponseHeaders(dst, src http.Header) {
	blocked := map[string]bool{
		"Connection": true, "Proxy-Connection": true, "Keep-Alive": true, "Te": true,
		"Transfer-Encoding": true, "Trailer": true, "Upgrade": true, "Proxy-Authenticate": true,
		"Proxy-Authorization": true, "Set-Cookie": true, "Alt-Svc": true, "Location": true,
		"X-Gateway-Request-Id": true,
	}
	for _, value := range src.Values("Connection") {
		for _, key := range strings.Split(value, ",") {
			blocked[http.CanonicalHeaderKey(strings.TrimSpace(key))] = true
		}
	}
	for key, values := range src {
		if blocked[http.CanonicalHeaderKey(key)] || strings.HasPrefix(strings.ToLower(key), "access-control-") {
			continue
		}
		for _, value := range values {
			dst.Add(key, value)
		}
	}
}
