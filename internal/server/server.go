package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	"packdesk/internal/core"
	"packdesk/internal/pack"
)

const (
	DefaultPort = 4951
	CSPHeader   = "default-src 'self'; base-uri 'none'; form-action 'self'; frame-ancestors 'none'"

	maxSmallBodyBytes = 64 << 10
	maxPackBodyBytes  = 2 << 20
)

// Config configures the local PackDesk HTTP server.
type Config struct {
	Port       int
	DefaultDir string
	Version    string
	Assets     http.Handler
}

// ListenLoopback binds 127.0.0.1 starting at startPort, incrementing when busy.
func ListenLoopback(startPort int) (net.Listener, error) {
	if startPort <= 0 || startPort > 65535 {
		startPort = DefaultPort
	}
	for port := startPort; port <= 65535; port++ {
		ln, err := net.Listen("tcp4", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
		if err == nil {
			return ln, nil
		}
		if port == 65535 || !portUnavailable(err) {
			return nil, fmt.Errorf("bind loopback port: %w", err)
		}
	}
	return nil, errors.New("no loopback port available")
}

func portUnavailable(err error) bool {
	if errors.Is(err, syscall.EADDRINUSE) {
		return true
	}
	return runtime.GOOS == "windows" &&
		(errors.Is(err, syscall.Errno(10048)) || errors.Is(err, syscall.Errno(10013)))
}

// NewHandler constructs the PackDesk HTTP handler with Host validation,
// CrossOriginProtection, Origin check, and strict security headers on every response.
func NewHandler(host string, cfg Config) http.Handler {
	origin := "http://" + host
	defaultDir := resolveDefaultDir(cfg.DefaultDir)
	version := cfg.Version
	if version == "" {
		version = "dev"
	}

	mux := http.NewServeMux()
	if cfg.Assets != nil {
		mux.Handle("GET /{$}", cfg.Assets)
		mux.Handle("GET /styles.css", cfg.Assets)
		mux.Handle("GET /app.js", cfg.Assets)
		mux.Handle("GET /favicon.svg", cfg.Assets)
	} else {
		mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			_, _ = w.Write([]byte("PackDesk API server\n"))
		})
	}

	port := 0
	if _, p, err := net.SplitHostPort(host); err == nil {
		port, _ = strconv.Atoi(p)
	}

	mux.HandleFunc("GET /api/meta", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{
			"name":       "PackDesk",
			"version":    version,
			"url":        origin,
			"port":       port,
			"defaultDir": defaultDir,
		})
	})

	mux.HandleFunc("GET /api/browse", handleBrowse(defaultDir))
	mux.HandleFunc("POST /api/scan", handleScan(defaultDir))
	mux.HandleFunc("POST /api/diff/refs", handleDiffRefs(defaultDir))
	mux.HandleFunc("POST /api/pack", handlePack(defaultDir))
	mux.HandleFunc("POST /api/export", handleExport(defaultDir))

	guarded := http.NewCrossOriginProtection().Handler(mux)

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Security-Policy", CSPHeader)
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Cache-Control", "no-store")

		if r.Host != host {
			writeProblem(w, http.StatusForbidden, errors.New("use the loopback address printed by PackDesk"))
			return
		}
		if reqOrigin := r.Header.Get("Origin"); reqOrigin != "" && reqOrigin != origin {
			writeProblem(w, http.StatusForbidden, errors.New("cross-origin requests are disabled"))
			return
		}
		guarded.ServeHTTP(w, r)
	})
}

// Serve runs the HTTP server on listener until ctx is cancelled or Serve exits.
func Serve(ctx context.Context, listener net.Listener, cfg Config, out io.Writer) error {
	host := listener.Addr().String()
	url := "http://" + host

	srv := &http.Server{
		Handler:           NewHandler(host, cfg),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    64 << 10,
		BaseContext:       func(net.Listener) context.Context { return ctx },
	}

	fmt.Fprintf(out, "PackDesk running at %s\n", url)
	fmt.Fprintln(out, "Press Ctrl+C to stop.")

	errCh := make(chan error, 1)
	go func() { errCh <- srv.Serve(listener) }()

	select {
	case err := <-errCh:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if err := srv.Shutdown(shutdownCtx); err != nil {
			_ = srv.Close()
			return err
		}
		return nil
	}
}

type scanRequest struct {
	Root             string `json:"root"`
	RespectGitignore *bool  `json:"respectGitignore"`
	SkipDefaultDirs  *bool  `json:"skipDefaultDirs"`
	SkipLockfiles    *bool  `json:"skipLockfiles"`
	SkipHidden       *bool  `json:"skipHidden"`
	MaxFileBytes     int64  `json:"maxFileBytes"`
}

func handleScan(defaultDir string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var req scanRequest
		if err := decodeJSONBody(w, r, maxSmallBodyBytes, &req); err != nil {
			writeProblem(w, http.StatusBadRequest, err)
			return
		}
		root := resolveRoot(req.Root, defaultDir)
		if root == "" {
			writeProblem(w, http.StatusBadRequest, errors.New("directory path is required"))
			return
		}

		opts := core.DefaultScanOptions(root)
		if req.RespectGitignore != nil {
			opts.RespectGitignore = *req.RespectGitignore
		}
		if req.SkipDefaultDirs != nil {
			opts.SkipDefaultDirs = *req.SkipDefaultDirs
		}
		if req.SkipLockfiles != nil {
			opts.SkipLockfiles = *req.SkipLockfiles
		}
		if req.SkipHidden != nil {
			opts.SkipHidden = *req.SkipHidden
		}
		if req.MaxFileBytes > 0 {
			opts.MaxFileBytes = req.MaxFileBytes
		}

		result, err := core.ScanDirectory(opts)
		if err != nil {
			writeProblem(w, http.StatusBadRequest, err)
			return
		}
		gitInfo := pack.DetectGitRepo(r.Context(), result.Root)

		writeJSON(w, http.StatusOK, map[string]any{
			"scan": result,
			"git":  gitInfo,
		})
	}
}

type diffRefsRequest struct {
	Root string `json:"root"`
}

func handleDiffRefs(defaultDir string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var req diffRefsRequest
		if err := decodeJSONBody(w, r, maxSmallBodyBytes, &req); err != nil {
			writeProblem(w, http.StatusBadRequest, err)
			return
		}
		root := resolveRoot(req.Root, defaultDir)
		if root == "" {
			writeProblem(w, http.StatusBadRequest, errors.New("directory path is required"))
			return
		}
		writeJSON(w, http.StatusOK, pack.DetectGitRepo(r.Context(), root))
	}
}

type packRequest struct {
	Mode           string   `json:"mode"`
	Root           string   `json:"root"`
	Files          []string `json:"files"`
	Redact         *bool    `json:"redact"`
	IncludeTree    *bool    `json:"includeTree"`
	IncludePreview bool     `json:"includePreview"`
	MaxFileBytes   int64    `json:"maxFileBytes"`
	DiffScope      string   `json:"diffScope"`
	BaseRef        string   `json:"baseRef"`
	IncludeContext bool     `json:"includeContext"`
	ChunkMaxBytes  int64    `json:"chunkMaxBytes"`
	ChunkMaxTokens int      `json:"chunkMaxTokens"`
	ChunkPrefix    string   `json:"chunkPrefix"`
}

func buildPackFromRequest(r *http.Request, req packRequest, defaultDir string) (pack.PackOutput, error) {
	root := resolveRoot(req.Root, defaultDir)
	if root == "" {
		return pack.PackOutput{}, errors.New("directory path is required")
	}
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return pack.PackOutput{}, errors.New("invalid directory path")
	}
	redact := true
	if req.Redact != nil {
		redact = *req.Redact
	}
	includeTree := true
	if req.IncludeTree != nil {
		includeTree = *req.IncludeTree
	}

	mode := strings.ToLower(strings.TrimSpace(req.Mode))
	if mode == "" {
		mode = "bundle"
	}

	switch mode {
	case "bundle":
		if len(req.Files) == 0 {
			return pack.PackOutput{}, errors.New("select at least one file to pack")
		}
		return pack.BuildBundle(pack.BundleRequest{
			Root:           absRoot,
			Files:          req.Files,
			Redact:         redact,
			IncludeTree:    includeTree,
			IncludePreview: req.IncludePreview,
			MaxFileBytes:   req.MaxFileBytes,
		})
	case "diff":
		return pack.BuildDiffPack(r.Context(), pack.DiffRequest{
			Root:           absRoot,
			Scope:          req.DiffScope,
			BaseRef:        req.BaseRef,
			IncludeContext: req.IncludeContext,
			Redact:         redact,
			IncludePreview: req.IncludePreview,
			MaxFileBytes:   req.MaxFileBytes,
		})
	case "chunk":
		if len(req.Files) == 0 {
			return pack.PackOutput{}, errors.New("select at least one file to chunk")
		}
		return pack.BuildChunks(pack.ChunkRequest{
			Root:           absRoot,
			Files:          req.Files,
			MaxBytes:       req.ChunkMaxBytes,
			MaxTokens:      req.ChunkMaxTokens,
			Prefix:         req.ChunkPrefix,
			Redact:         redact,
			IncludePreview: req.IncludePreview,
			MaxFileBytes:   req.MaxFileBytes,
		})
	default:
		return pack.PackOutput{}, fmt.Errorf("unsupported mode %q", req.Mode)
	}
}

func handlePack(defaultDir string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var req packRequest
		if err := decodeJSONBody(w, r, maxPackBodyBytes, &req); err != nil {
			writeProblem(w, http.StatusBadRequest, err)
			return
		}
		out, err := buildPackFromRequest(r, req, defaultDir)
		if err != nil {
			writeProblem(w, http.StatusBadRequest, err)
			return
		}
		writeJSON(w, http.StatusOK, out)
	}
}

type exportRequest struct {
	packRequest
	OutputDir string `json:"outputDir"`
	Filename  string `json:"filename"`
	Overwrite bool   `json:"overwrite"`
}

func handleExport(defaultDir string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var req exportRequest
		if err := decodeJSONBody(w, r, maxPackBodyBytes, &req); err != nil {
			writeProblem(w, http.StatusBadRequest, err)
			return
		}
		if strings.TrimSpace(req.OutputDir) == "" {
			writeProblem(w, http.StatusBadRequest, errors.New("output directory is required"))
			return
		}

		// Never persist raw original lines in export path; build with preview disabled.
		packReq := req.packRequest
		packReq.IncludePreview = false
		out, err := buildPackFromRequest(r, packReq, defaultDir)
		if err != nil {
			writeProblem(w, http.StatusBadRequest, err)
			return
		}

		var files []pack.ExportFile
		if out.Mode == "chunk" {
			for _, ch := range out.Chunks {
				files = append(files, pack.ExportFile{Filename: ch.Filename, Content: ch.Content})
			}
		} else {
			name := strings.TrimSpace(req.Filename)
			if name == "" {
				if out.Mode == "diff" {
					name = "packdesk-diff.md"
				} else {
					name = "packdesk-bundle.md"
				}
			}
			files = append(files, pack.ExportFile{Filename: name, Content: out.Content})
		}

		result, err := pack.WriteExportFiles(req.OutputDir, files, req.Overwrite)
		if err != nil {
			var conflict *pack.OverwriteConflictError
			if errors.As(err, &conflict) {
				writeJSON(w, http.StatusConflict, map[string]any{
					"error":          conflict.Error(),
					"needsOverwrite": true,
					"existing":       conflict.Existing,
				})
				return
			}
			writeProblem(w, http.StatusBadRequest, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"export":    result,
			"mode":      out.Mode,
			"hitsCount": len(out.Hits),
			"redacted":  out.Redacted,
		})
	}
}

func resolveRoot(requested, fallback string) string {
	trimmed := strings.TrimSpace(requested)
	if trimmed != "" {
		return trimmed
	}
	return fallback
}

func decodeJSONBody(w http.ResponseWriter, r *http.Request, maxBytes int64, dst any) error {
	mediaType, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if mediaType != "application/json" {
		return errors.New("expected application/json content type")
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBytes))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return err
	}
	if err := dec.Decode(new(json.RawMessage)); err != io.EOF {
		return errors.New("expected a single JSON object")
	}
	return nil
}

func writeProblem(w http.ResponseWriter, status int, err error) {
	writeJSON(w, status, map[string]string{"error": err.Error()})
}

func writeJSON(w http.ResponseWriter, status int, data any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(data)
}
