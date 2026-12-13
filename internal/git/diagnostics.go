package git

import (
	"bytes"
	"io"
	"regexp"
	"strings"
)

var remoteURL = regexp.MustCompile(`[a-zA-Z][a-zA-Z0-9+.-]*://[^\s]+`)

// RedactURLs is for diagnostics only. Git must receive the original URL.
func RedactURLs(text string) string {
	if !strings.Contains(text, "://") {
		return text
	}
	return remoteURL.ReplaceAllStringFunc(text, func(url string) string {
		if strings.ContainsAny(url, "@?#") {
			return "[redacted URL]"
		}
		return url
	})
}

// Git can split credentials across writes. Buffer only the unfinished line,
// treating carriage returns as boundaries for clone and fetch progress.
type diagnosticWriter struct {
	dest    io.Writer
	pending []byte
}

func (w *diagnosticWriter) Write(p []byte) (int, error) {
	if end := bytes.LastIndexAny(p, "\r\n"); end >= 0 {
		w.pending = append(w.pending, p[:end+1]...)
		if err := w.flush(); err != nil {
			return 0, err
		}
		w.pending = append(w.pending, p[end+1:]...)
	} else {
		w.pending = append(w.pending, p...)
	}
	return len(p), nil
}

func (w *diagnosticWriter) flush() error {
	if len(w.pending) == 0 {
		return nil
	}
	_, err := io.WriteString(w.dest, RedactURLs(string(w.pending)))
	w.pending = w.pending[:0]
	return err
}
