package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"syscall"

	"packdesk/internal/server"
	"packdesk/internal/web"
)

var (
	version = "dev"
	commit  = "none"
)

func main() {
	port := flag.Int("port", server.DefaultPort, "Starting loopback TCP port (auto-increments if busy)")
	dir := flag.String("dir", ".", "Initial directory shown in the workbench")
	noOpen := flag.Bool("no-open", false, "Do not open the browser automatically on startup")
	showVersion := flag.Bool("version", false, "Print version information and exit")
	flag.Parse()

	if *showVersion {
		fmt.Printf("PackDesk %s (%s)\n", version, commit)
		return
	}

	absDir, err := filepath.Abs(*dir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "PackDesk: invalid directory: %v\n", err)
		os.Exit(1)
	}

	ln, err := server.ListenLoopback(*port)
	if err != nil {
		fmt.Fprintf(os.Stderr, "PackDesk: %v\n", err)
		os.Exit(1)
	}
	defer ln.Close()

	url := "http://" + ln.Addr().String()
	if !*noOpen {
		if err := openBrowser(url); err != nil {
			fmt.Fprintf(os.Stderr, "Open %s in your browser (%v)\n", url, err)
		}
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	cfg := server.Config{
		Port:       *port,
		DefaultDir: absDir,
		Version:    version,
		Assets:     web.Handler(),
	}
	if err := server.Serve(ctx, ln, cfg, os.Stdout); err != nil {
		fmt.Fprintf(os.Stderr, "PackDesk: %v\n", err)
		os.Exit(1)
	}
}

func openBrowser(address string) error {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "windows":
		cmd = exec.Command("rundll32.exe", "url.dll,FileProtocolHandler", address)
	case "darwin":
		cmd = exec.Command("open", address)
	default:
		cmd = exec.Command("xdg-open", address)
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	go func() { _ = cmd.Wait() }()
	return nil
}
