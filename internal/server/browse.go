package server

import (
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
)

type browseEntry struct {
	Name   string `json:"name"`
	Path   string `json:"path"`
	HasGit bool   `json:"hasGit"`
}

type browseResponse struct {
	CurrentPath string        `json:"currentPath"`
	ParentPath  string        `json:"parentPath"`
	Roots       []string      `json:"roots"`
	HomeDir     string        `json:"homeDir"`
	Cwd         string        `json:"cwd"`
	Directories []browseEntry `json:"directories"`
	Warning     string        `json:"warning,omitempty"`
}

var noiseDirs = map[string]bool{
	"node_modules":              true,
	"bower_components":          true,
	"__pycache__":               true,
	"$recycle.bin":              true,
	"system volume information": true,
}

func handleBrowse(fallback string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if err := validateBrowseRequest(r); err != nil {
			writeProblem(w, http.StatusForbidden, err)
			return
		}

		showHidden, _ := strconv.ParseBool(r.URL.Query().Get("showHidden"))
		cwd := resolveDefaultDir(fallback)
		homeDir, err := os.UserHomeDir()
		if err != nil {
			homeDir = ""
		} else {
			homeDir = filepath.Clean(homeDir)
		}

		rawPath := strings.TrimSpace(r.URL.Query().Get("path"))
		if rawPath == "" {
			rawPath = cwd
		}
		if strings.ContainsRune(rawPath, 0) {
			writeProblem(w, http.StatusBadRequest, errors.New("invalid directory path"))
			return
		}
		absPath, err := filepath.Abs(rawPath)
		if err != nil {
			writeProblem(w, http.StatusBadRequest, errors.New("invalid directory path"))
			return
		}
		currentPath := filepath.Clean(absPath)

		resp := browseResponse{
			CurrentPath: currentPath,
			ParentPath:  parentOf(currentPath),
			Roots:       listRoots(),
			HomeDir:     homeDir,
			Cwd:         cwd,
			Directories: []browseEntry{},
		}

		info, err := os.Stat(currentPath)
		if err != nil {
			if errors.Is(err, os.ErrPermission) {
				resp.Warning = "Permission denied: cannot open this directory."
				writeJSON(w, http.StatusOK, resp)
				return
			}
			writeProblem(w, http.StatusBadRequest, err)
			return
		}
		if !info.IsDir() {
			writeProblem(w, http.StatusBadRequest, errors.New("path is not a directory"))
			return
		}

		entries, err := os.ReadDir(currentPath)
		if err != nil {
			if errors.Is(err, os.ErrPermission) {
				resp.Warning = "Permission denied: cannot read this directory."
			} else {
				resp.Warning = "Unable to read directory: " + err.Error()
			}
			writeJSON(w, http.StatusOK, resp)
			return
		}

		dirs := make([]browseEntry, 0, len(entries))
		for _, entry := range entries {
			name := entry.Name()
			if !showHidden && isHiddenOrNoise(name) {
				continue
			}
			fullPath := filepath.Join(currentPath, name)
			isDir := entry.IsDir()
			if !isDir && entry.Type()&os.ModeSymlink != 0 {
				if targetInfo, statErr := os.Stat(fullPath); statErr == nil && targetInfo.IsDir() {
					isDir = true
				}
			}
			if !isDir {
				continue
			}
			dirs = append(dirs, browseEntry{
				Name:   name,
				Path:   fullPath,
				HasGit: hasGitDir(fullPath),
			})
		}

		slices.SortFunc(dirs, func(a, b browseEntry) int {
			if cmp := strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)); cmp != 0 {
				return cmp
			}
			return strings.Compare(a.Name, b.Name)
		})
		resp.Directories = dirs
		writeJSON(w, http.StatusOK, resp)
	}
}

func validateBrowseRequest(r *http.Request) error {
	if !isLoopbackHost(r.Host) {
		return errors.New("browse endpoint only accepts loopback hosts")
	}
	if r.Header.Get("X-PackDesk-Request") == "1" || strings.EqualFold(r.Header.Get("Sec-Fetch-Site"), "same-origin") {
		return nil
	}
	return errors.New("missing same-origin request header")
}

func isLoopbackHost(hostport string) bool {
	if hostport == "" {
		return false
	}
	host := hostport
	if h, _, err := net.SplitHostPort(hostport); err == nil {
		host = h
	} else {
		host = strings.TrimPrefix(strings.TrimSuffix(host, "]"), "[")
	}
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func resolveDefaultDir(fallback string) string {
	if fallback != "" {
		if abs, err := filepath.Abs(fallback); err == nil {
			return filepath.Clean(abs)
		}
	}
	if wd, err := os.Getwd(); err == nil {
		return filepath.Clean(wd)
	}
	return ""
}

func parentOf(p string) string {
	parent := filepath.Dir(p)
	if parent == p {
		return ""
	}
	return parent
}

func isHiddenOrNoise(name string) bool {
	if strings.HasPrefix(name, ".") {
		return true
	}
	return noiseDirs[strings.ToLower(name)]
}

func hasGitDir(dir string) bool {
	_, err := os.Lstat(filepath.Join(dir, ".git"))
	return err == nil
}

func listRoots() []string {
	if runtime.GOOS != "windows" {
		return []string{"/"}
	}
	roots := make([]string, 0, 8)
	for letter := 'A'; letter <= 'Z'; letter++ {
		drive := string(letter) + `:\`
		if info, err := os.Stat(drive); err == nil && info.IsDir() {
			roots = append(roots, drive)
		}
	}
	return roots
}
