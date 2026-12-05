// Command githubbackup is the service behind the Synology package "GitHub
// Backup": it serves the configuration interface and runs the scheduled backup.
package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"sync"
	"syscall"
	// Embeds the IANA time zone database so a configured zone such as
	// Europe/Berlin resolves even on a DSM image without /usr/share/zoneinfo.
	_ "time/tzdata"

	"github.com/marvingerstner/synology-github-backup/internal/backup"
	"github.com/marvingerstner/synology-github-backup/internal/config"
	"github.com/marvingerstner/synology-github-backup/internal/logging"
	"github.com/marvingerstner/synology-github-backup/internal/report"
	"github.com/marvingerstner/synology-github-backup/internal/scheduler"
	"github.com/marvingerstner/synology-github-backup/internal/web"
)

// version is stamped by build.sh via -ldflags.
var version = "dev"

// defaultVarDir is where the Synology package keeps its writable state.
const defaultVarDir = "/var/packages/GitHubBackup/var"

func main() {
	var (
		varDir      = flag.String("var-dir", defaultVarDir, "directory for configuration, state and logs")
		port        = flag.Int("port", 8477, "TCP port for the web interface")
		listen      = flag.String("listen", "", "address to bind to (empty means all interfaces)")
		logToStderr = flag.Bool("stderr", false, "also write the log to stderr")
		showVersion = flag.Bool("version", false, "print the version and exit")
	)
	flag.Parse()

	if *showVersion {
		fmt.Println("GitHub Backup", version)
		return
	}

	if err := run(*varDir, *listen, *port, *logToStderr); err != nil {
		fmt.Fprintln(os.Stderr, "github-backup:", err)
		os.Exit(1)
	}
}

func run(varDir, listen string, port int, alsoStderr bool) error {
	if err := os.MkdirAll(varDir, 0o750); err != nil {
		return fmt.Errorf("cannot create %s: %w", varDir, err)
	}

	logPath := filepath.Join(varDir, "app.log")
	logFile, err := logging.OpenFile(logPath)
	if err != nil {
		// Losing the log file is not a reason to refuse to start; the service
		// still works and stderr is captured by the package framework.
		fmt.Fprintln(os.Stderr, "github-backup: continuing without a log file:", err)
		logFile = nil
		logPath = ""
	} else {
		defer logFile.Close()
	}

	var sink io.Writer = os.Stderr
	switch {
	case logFile != nil && alsoStderr:
		sink = io.MultiWriter(logFile, os.Stderr)
	case logFile != nil:
		sink = logFile
	}
	log := logging.New(sink, logging.NewRing(2000))
	log.Infof("GitHub Backup %s starting, state directory %s", version, varDir)

	cfgStore, err := config.NewStore(filepath.Join(varDir, "config.json"), filepath.Join(varDir, ".key"))
	if err != nil {
		return err
	}
	cfg := cfgStore.Get()
	logging.RegisterSecret(cfg.GitHub.Token)
	logging.RegisterSecret(cfg.SMTP.Password)

	stateStore, err := backup.NewStateStore(filepath.Join(varDir, "state.json"))
	if err != nil {
		return err
	}

	runner := backup.NewRunner(cfgStore, stateStore, log)
	runner.SetNotifier(report.NewNotifier(log))

	sched := scheduler.New(cfgStore, stateStore, runner, log)

	server, err := web.New(cfgStore, stateStore, runner, sched, log, logPath)
	if err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		sched.Run(ctx)
	}()

	addr := net.JoinHostPort(listen, fmt.Sprint(port))
	serveErr := server.Serve(ctx, addr)

	// A cancelled run leaves temporary clones behind; give it a moment to
	// unwind before the process exits.
	runner.Cancel()
	wg.Wait()
	log.Infof("stopped")

	return serveErr
}
