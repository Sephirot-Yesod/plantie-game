package httpx

import (
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"regexp"
	"runtime/debug"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
)

// Middleware wraps a handler.
type Middleware func(http.Handler) http.Handler

// Chain applies middleware so that the first one is the outermost.
func Chain(h http.Handler, mws ...Middleware) http.Handler {
	for i := len(mws) - 1; i >= 0; i-- {
		h = mws[i](h)
	}
	return h
}

// Header names used by the API.
const (
	HeaderRequestID      = "X-Request-Id"
	HeaderInstallationID = "X-Installation-Id"
	HeaderDeviceKey      = "X-Device-Key"
	HeaderIdempotencyKey = "Idempotency-Key"
)

var requestIDPattern = regexp.MustCompile(`^[A-Za-z0-9_.-]{8,64}$`)

// WithRequestInfo creates the RequestInfo for each request and echoes the request id.
// trustedProxyHops is the number of reverse proxies in front of the server that append to
// X-Forwarded-For; 0 means the socket address is the client.
func WithRequestInfo(trustedProxyHops int, resolve LocaleResolver) Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			id := r.Header.Get(HeaderRequestID)
			if !requestIDPattern.MatchString(id) {
				id = uuid.Must(uuid.NewV7()).String()
			}
			info := &RequestInfo{
				RequestID:      id,
				ClientIP:       clientIP(r, trustedProxyHops),
				QueryLang:      r.URL.Query().Get("lang"),
				AcceptLanguage: r.Header.Get("Accept-Language"),
				resolve:        resolve,
			}
			if raw := r.Header.Get(HeaderInstallationID); raw != "" {
				if parsed, err := uuid.Parse(raw); err == nil {
					info.InstallationID = &parsed
				}
			}
			w.Header().Set(HeaderRequestID, id)
			next.ServeHTTP(w, r.WithContext(WithInfo(r.Context(), info)))
		})
	}
}

func clientIP(r *http.Request, trustedProxyHops int) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	if trustedProxyHops <= 0 {
		return host
	}
	// Each trusted proxy appends the address it saw, so with N proxies the client is the
	// N-th entry from the right. Anything further left was supplied by the caller.
	var chain []string
	for _, header := range r.Header.Values("X-Forwarded-For") {
		for _, part := range strings.Split(header, ",") {
			if part = strings.TrimSpace(part); part != "" {
				chain = append(chain, part)
			}
		}
	}
	if idx := len(chain) - trustedProxyHops; idx >= 0 && idx < len(chain) {
		if ip := net.ParseIP(chain[idx]); ip != nil {
			return ip.String()
		}
	}
	return host
}

// statusRecorder remembers what was written so it can be logged.
type statusRecorder struct {
	http.ResponseWriter
	status int
	bytes  int64
	wrote  bool
}

func (s *statusRecorder) WriteHeader(code int) {
	if !s.wrote {
		s.status, s.wrote = code, true
	}
	s.ResponseWriter.WriteHeader(code)
}

func (s *statusRecorder) Write(b []byte) (int, error) {
	if !s.wrote {
		s.WriteHeader(http.StatusOK)
	}
	n, err := s.ResponseWriter.Write(b)
	s.bytes += int64(n)
	return n, err
}

// Unwrap lets http.ResponseController reach the underlying writer.
func (s *statusRecorder) Unwrap() http.ResponseWriter { return s.ResponseWriter }

// Observe recovers from panics (answering 500 in the normal envelope) and writes one
// access-log line per request. It never logs headers or bodies, so tokens, device keys
// and sign-in codes cannot end up in logs.
func (rs *Responder) Observe(quietPaths ...string) Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			start := time.Now()
			rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}

			defer func() {
				if p := recover(); p != nil {
					if p == http.ErrAbortHandler {
						panic(p)
					}
					rs.Log.Error("panic in handler", "panic", fmt.Sprint(p), "stack", string(debug.Stack()),
						"request_id", Info(r.Context()).RequestID, "path", r.URL.Path)
					if !rec.wrote {
						rs.Error(rec, r, Internal(fmt.Errorf("panic: %v", p)))
					}
				}

				info := Info(r.Context())
				level := slog.LevelInfo
				if slices.Contains(quietPaths, r.URL.Path) {
					level = slog.LevelDebug
				}
				attrs := []any{
					"method", r.Method, "path", r.URL.Path, "status", rec.status,
					"duration_ms", time.Since(start).Milliseconds(), "bytes", rec.bytes,
					"request_id", info.RequestID, "ip", info.ClientIP,
				}
				if op := info.Operation(); op != "" {
					attrs = append(attrs, "operation", op)
				}
				if p := info.Principal(); p != nil {
					attrs = append(attrs, "user_id", p.UserID.String())
				}
				if d := info.Device(); d != nil {
					attrs = append(attrs, "device_id", d.DeviceID.String())
				}
				rs.Log.Log(r.Context(), level, "request", attrs...)
			}()

			next.ServeHTTP(rec, r)
		})
	}
}

// LimitBody caps request bodies. limitFor returns the cap in bytes for a request.
func LimitBody(limitFor func(r *http.Request) int64) Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Body != nil && r.Body != http.NoBody {
				r.Body = http.MaxBytesReader(w, r.Body, limitFor(r))
			}
			next.ServeHTTP(w, r)
		})
	}
}

// CORS allows browser calls from the listed origins. With an empty list it does nothing,
// which is the default: the iOS app does not need it and the simulator proxies same-origin.
func CORS(allowedOrigins []string) Middleware {
	return func(next http.Handler) http.Handler {
		if len(allowedOrigins) == 0 {
			return next
		}
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			origin := r.Header.Get("Origin")
			if origin != "" && slices.Contains(allowedOrigins, origin) {
				h := w.Header()
				h.Set("Access-Control-Allow-Origin", origin)
				h.Add("Vary", "Origin")
				h.Set("Access-Control-Expose-Headers", "ETag, X-Request-Id, Retry-After")
				if r.Method == http.MethodOptions && r.Header.Get("Access-Control-Request-Method") != "" {
					h.Set("Access-Control-Allow-Methods", "GET, POST, PUT, PATCH, DELETE, OPTIONS")
					h.Set("Access-Control-Allow-Headers",
						"Authorization, Content-Type, Accept-Language, If-None-Match, Idempotency-Key, X-Installation-Id, X-Device-Key, X-Request-Id, X-Dev-Token")
					h.Set("Access-Control-Max-Age", "600")
					w.WriteHeader(http.StatusNoContent)
					return
				}
			}
			next.ServeHTTP(w, r)
		})
	}
}
