package main

import (
	"context"
	"errors"
	"flag"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"qoderhub/internal/gateway"
)

func main() {
	config := flag.String("config", "", "config path (default: hub.json beside the executable)")
	check := flag.Bool("check", false, "validate configuration and exit")
	initConfig := flag.Bool("init", false, "create a new portable configuration and credentials")
	flag.Parse()
	logger := slog.New(slog.NewJSONHandler(os.Stderr, nil))
	if *config == "" {
		executable, err := os.Executable()
		if err != nil {
			logger.Error("determine the executable directory", "error", err)
			os.Exit(1)
		}
		*config = filepath.Join(filepath.Dir(executable), "hub.json")
	}
	if *initConfig {
		if err := gateway.InitConfig(*config); err != nil {
			logger.Error("could not initialize portable configuration", "error", err)
			os.Exit(1)
		}
		logger.Info("created config and hub-secrets.json", "config", *config)
		return
	}
	cfg, err := gateway.LoadConfig(*config)
	if err != nil {
		logger.Error("configuration rejected", "error", err)
		os.Exit(1)
	}
	if *check {
		logger.Info("configuration valid", "api", cfg.PublicAddr(), "admin", cfg.AdminAddr(), "admin_path", cfg.AdminPath())
		return
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := serve(ctx, cfg, logger); err != nil {
		logger.Error("gateway stopped", "error", err)
		os.Exit(1)
	}
}

func listen(address string) (net.Listener, error) {
	host, _, _ := net.SplitHostPort(address)
	if host == "0.0.0.0" {
		// A wildcard "tcp" listener can include IPv6 on dual-stack hosts.
		return net.Listen("tcp4", address)
	}
	return net.Listen("tcp", address)
}

func serve(ctx context.Context, cfg *gateway.Config, logger *slog.Logger) error {
	g := gateway.New(cfg, logger)
	defer g.CloseIdleConnections()
	service, cancelService := context.WithCancel(ctx)
	defer cancelService()
	api := &http.Server{
		Addr: cfg.PublicAddr(), Handler: g.Public(), ReadHeaderTimeout: 5 * time.Second,
		IdleTimeout: 60 * time.Second, MaxHeaderBytes: 32 << 10,
	}
	if cfg.SharedPort() {
		api.Handler = g.Combined()
	}
	apiListener, err := listen(api.Addr)
	if err != nil {
		return err
	}
	defer apiListener.Close()
	var adminListener net.Listener
	var admin *http.Server
	if !cfg.SharedPort() {
		admin = &http.Server{
			Addr: cfg.AdminAddr(), Handler: g.Admin(), ReadHeaderTimeout: 5 * time.Second,
			ReadTimeout: 10 * time.Second, WriteTimeout: 40 * time.Second,
			IdleTimeout: 30 * time.Second, MaxHeaderBytes: 32 << 10,
		}
		adminListener, err = listen(admin.Addr)
		if err != nil {
			return err
		}
		defer adminListener.Close()
	}

	serverError := make(chan error, 2)
	go g.Run(service)
	go func() { serverError <- api.Serve(apiListener) }()
	servers := []*http.Server{api}
	if admin != nil {
		go func() { serverError <- admin.Serve(adminListener) }()
		servers = append(servers, admin)
	}
	logger.Info("gateway listening", "api", apiListener.Addr(), "admin", cfg.AdminAddr(), "admin_path", cfg.AdminPath())

	select {
	case <-ctx.Done():
	case err = <-serverError:
	}
	cancelService()
	wait, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	var shutdown sync.WaitGroup
	for _, server := range servers {
		shutdown.Add(1)
		go func() {
			defer shutdown.Done()
			if stopErr := server.Shutdown(wait); stopErr != nil {
				_ = server.Close()
			}
		}()
	}
	shutdown.Wait()
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}
