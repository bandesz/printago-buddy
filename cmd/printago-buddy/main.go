// Package main is the entry point for the printago-buddy daemon.
package main

import (
	"context"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"github.com/robfig/cron/v3"

	"github.com/bandesz/printago-buddy/internal/config"
	"github.com/bandesz/printago-buddy/internal/jobs"
	"github.com/bandesz/printago-buddy/internal/printago"
	"github.com/bandesz/printago-buddy/internal/realtime"
	"github.com/bandesz/printago-buddy/internal/smartqueue"
	"github.com/bandesz/printago-buddy/internal/web"
)

func main() {
	cfg, err := config.Load()
	if err != nil {
		slog.Error("failed to load config", "error", err)
		os.Exit(1)
	}

	client := printago.NewStore(printago.NewClient(cfg.APIKey, cfg.StoreID))
	scheduler := smartqueue.NewScheduler(client, smartqueue.Config{
		PollInterval: cfg.QueuePollInterval,
		StateFile:    cfg.SmartQueueStateFile,
	})
	schedCtx, stopScheduler := context.WithCancel(context.Background())

	session := realtime.NewSession(realtime.NewSessionConfig(cfg.StoreID, cfg.APIKey))
	session.SetStore(client)

	webSrv, err := web.NewServer(client, scheduler, cfg.WebPort)
	if err != nil {
		slog.Error("failed to create web server", "error", err)
		os.Exit(1)
	}
	webSrv.SetDataStatus(client.DataStatusText)
	webSrv.SetPrinterStats(session.PrinterStats)
	hub := web.NewHub(webSrv)
	session.SetPrintProgressNotify(func() {
		hub.Refresh(schedCtx)
	})
	scheduler.SetPlanListener(hub.PlanListener())
	client.SetOnChange(func() {
		hub.Refresh(schedCtx)
	})
	if ha := startHomeAssistant(cfg.HomeAssistantURL, cfg.HomeAssistantToken, webSrv.SetPlugs, func() { hub.Refresh(schedCtx) }); ha != nil {
		go func() {
			_ = ha.Run(schedCtx)
		}()
	}

	go hub.Start(schedCtx)
	go client.Run(schedCtx)
	go func() {
		if runErr := scheduler.Run(schedCtx); runErr != nil && schedCtx.Err() == nil {
			slog.Error("smart queue scheduler stopped", "error", runErr)
			os.Exit(1)
		}
	}()
	go func() {
		if runErr := session.Run(schedCtx, nil); runErr != nil && schedCtx.Err() == nil {
			slog.Error("realtime session stopped", "error", runErr)
		}
	}()

	tagger := jobs.NewFilamentTaggerJob(client)

	c := cron.New()
	// Run every minute.
	_, err = c.AddJob("* * * * *", tagger)
	if err != nil {
		slog.Error("failed to register cron job", "error", err)
		os.Exit(1)
	}
	c.Start()

	go func() {
		if err := webSrv.Start(); err != nil {
			slog.Error("web server error", "error", err)
			os.Exit(1)
		}
	}()

	slog.Info("printago-buddy started")

	quit := make(chan os.Signal, 1)
	signal.Notify(quit, syscall.SIGINT, syscall.SIGTERM)
	<-quit

	slog.Info("shutting down")
	stopScheduler()
	// Stop blocks until all running jobs finish.
	<-c.Stop().Done()
	slog.Info("stopped")
}
