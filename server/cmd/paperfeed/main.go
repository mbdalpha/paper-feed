// Command paperfeed collects papers for the configured topics, rates them with an LLM and
// publishes them as a static catalog (docs/catalog-v1.md).
package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"os/signal"
	"strconv"
	"syscall"

	"github.com/mbdalpha/paper-feed/server/internal/catalog"
	"github.com/mbdalpha/paper-feed/server/internal/config"
	"github.com/mbdalpha/paper-feed/server/internal/httpx"
	"github.com/mbdalpha/paper-feed/server/internal/pipeline"
	"github.com/mbdalpha/paper-feed/server/internal/serve"
)

// version is set by the Nix build.
var version = "dev"

const usage = `usage: paperfeed <command> [flags]

commands:
  refresh --config FILE       fetch, rate and publish every topic once
  serve --config FILE         serve the catalog over HTTP, with no access log
  check-config --config FILE  check the config without reading any key file
  validate [--config FILE] [DIR]
                              check a catalog against catalog format v1; DIR
                              holds v1/ and defaults to the config's public_dir
  version                     print the version
`

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprint(stderr, usage)
		return 2
	}
	cmd, args := args[0], args[1:]
	flags := flag.NewFlagSet(cmd, flag.ContinueOnError)
	flags.SetOutput(stderr)
	configPath := flags.String("config", "", "path to the TOML config")
	var socketActivation bool
	if cmd == "serve" {
		flags.BoolVar(&socketActivation, "socket-activation", false, "serve on a Unix listener from systemd")
	}
	if err := flags.Parse(args); err != nil {
		return 2
	}
	log := logger(stderr)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	loadConfig := func() (*config.Config, bool) {
		if *configPath == "" {
			fmt.Fprintf(stderr, "paperfeed %s: --config is required\n", cmd)
			return nil, false
		}
		cfg, err := config.Load(*configPath)
		if err != nil {
			fmt.Fprintf(stderr, "paperfeed: %v\n", err)
			return nil, false
		}
		return cfg, true
	}

	switch cmd {
	case "refresh":
		cfg, ok := loadConfig()
		if !ok {
			return 1
		}
		runner := pipeline.New(cfg, httpx.New("paperfeed/"+version), log)
		if err := runner.Refresh(ctx); err != nil {
			log.Error("refresh failed", "err", err)
			return 1
		}
		log.Info("refresh done", "public_dir", cfg.Server.PublicDir)
	case "serve":
		cfg, ok := loadConfig()
		if !ok {
			return 1
		}
		ready := func(addr net.Addr) { log.Info("serving", "dir", cfg.Server.PublicDir, "addr", addr.String()) }
		if err := runServer(ctx, cfg, socketActivation, ready); err != nil {
			log.Error("serve failed", "err", err)
			return 1
		}
	case "check-config":
		cfg, ok := loadConfig()
		if !ok {
			return 1
		}
		fmt.Fprintf(stdout, "%s: %d providers, %d topics\n", *configPath, len(cfg.Providers), len(cfg.Topics))
	case "validate":
		dir := flags.Arg(0)
		if dir == "" {
			cfg, ok := loadConfig()
			if !ok {
				return 1
			}
			dir = cfg.Server.PublicDir
		}
		if err := catalog.Validate(os.DirFS(dir)); err != nil {
			fmt.Fprintf(stderr, "%s is not a valid catalog:\n%v\n", dir, err)
			return 1
		}
		fmt.Fprintf(stdout, "%s is a valid v1 catalog\n", dir)
	case "version":
		fmt.Fprintln(stdout, version)
	default:
		fmt.Fprint(stderr, usage)
		return 2
	}
	return 0
}

func runServer(ctx context.Context, cfg *config.Config, socketActivation bool, ready func(net.Addr)) error {
	if !socketActivation {
		return serve.Run(ctx, cfg.Server.Listen, cfg.Server.PublicDir, ready)
	}
	if os.Getenv("LISTEN_PID") != strconv.Itoa(os.Getpid()) || os.Getenv("LISTEN_FDS") != "1" {
		return fmt.Errorf("socket activation requires one listener from systemd")
	}
	fd := os.NewFile(3, "systemd listener")
	ln, err := net.FileListener(fd)
	fd.Close()
	if err != nil {
		return fmt.Errorf("open systemd listener: %w", err)
	}
	if _, ok := ln.(*net.UnixListener); !ok {
		ln.Close()
		return fmt.Errorf("socket activation requires a Unix listener")
	}
	return serve.RunOn(ctx, ln, cfg.Server.PublicDir, ready)
}

// logger writes to stderr. Under systemd, the journal adds the time, so the lines leave it out.
func logger(w io.Writer) *slog.Logger {
	opts := &slog.HandlerOptions{}
	if os.Getenv("JOURNAL_STREAM") != "" {
		opts.ReplaceAttr = func(groups []string, a slog.Attr) slog.Attr {
			if len(groups) == 0 && a.Key == slog.TimeKey {
				return slog.Attr{}
			}
			return a
		}
	}
	return slog.New(slog.NewTextHandler(w, opts))
}
