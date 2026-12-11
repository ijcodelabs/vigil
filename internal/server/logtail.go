package server

import (
	"context"
	"io"
	"net/http"
	"strings"
	"time"
)

// Live tail for the interface (Explore > Logs > Live tail). The log store
// streams matching lines as they come and nothing while none do, so a quiet
// tail looked dead to every proxy on the way and was cut, and the server's
// write timeout ended every tail after ten minutes. This handler streams the
// store's answer itself: without a write deadline, with an empty line when
// nothing was sent for a while (the page skips empty lines), and for at most
// an hour, after which the page opens a new one.
//
// The store's own path (/select/logsql/tail, for tools that expect a
// VictoriaLogs) stays a plain proxy without the empty lines, which a tool
// might not expect; it gets the write deadline lifted too.

var (
	tailKeepAlive = 15 * time.Second
	tailMaxLife   = time.Hour
)

func (s *Server) handleLogsTail(keepAlive bool) http.HandlerFunc {
	return s.asks(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), tailMaxLife)
		defer cancel()
		up, err := http.NewRequestWithContext(ctx, http.MethodPost, s.logs.JoinPath("/select/logsql/tail").String(),
			strings.NewReader(r.Form.Encode()))
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		up.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		// Asked for gzip, the store sends nothing, not even its headers, until
		// a line matches: a quiet tail then hangs with no answer at all. Go's
		// client would ask for gzip by itself, and browsers always do.
		up.Header.Set("Accept-Encoding", "identity")
		// The tail lasts as long as it lasts: no client timeout here.
		resp, err := http.DefaultTransport.RoundTrip(up)
		if err != nil {
			http.Error(w, "log store unreachable: "+err.Error(), http.StatusBadGateway)
			return
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
			http.Error(w, strings.TrimSpace(string(body)), resp.StatusCode)
			return
		}
		rc := http.NewResponseController(w)
		rc.SetWriteDeadline(time.Time{}) // the server's write timeout would end it
		w.Header().Set("Content-Type", "application/stream+json")
		w.Header().Set("X-Accel-Buffering", "no") // a buffering proxy would hold the lines
		w.WriteHeader(http.StatusOK)
		rc.Flush()

		chunks := make(chan []byte)
		go func() {
			defer close(chunks)
			buf := make([]byte, 32<<10)
			for {
				n, err := resp.Body.Read(buf)
				if n > 0 {
					b := make([]byte, n)
					copy(b, buf[:n])
					select {
					case chunks <- b:
					case <-ctx.Done():
						return
					}
				}
				if err != nil {
					return
				}
			}
		}()
		tick := time.NewTicker(tailKeepAlive / 3)
		defer tick.Stop()
		lastWrite := time.Now()
		for {
			select {
			case b, ok := <-chunks:
				if !ok {
					return // the store ended it, or the hour is up: the page reconnects
				}
				if _, err := w.Write(b); err != nil {
					return
				}
				rc.Flush()
				lastWrite = time.Now()
			case <-tick.C:
				if keepAlive && time.Since(lastWrite) >= tailKeepAlive {
					if _, err := w.Write([]byte("\n")); err != nil {
						return
					}
					rc.Flush()
					lastWrite = time.Now()
				}
			case <-ctx.Done():
				return
			}
		}
	})
}
