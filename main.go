// Payroll service: per-employee salary structures and monthly payslips.
// Payslips are computed from geo-verified attendance (present days), approved
// leave, and the company holiday calendar — LOP is derived, never keyed in.
// Standalone microservice — build & host independently.
package main

import (
	"context"
	"log/slog"
	"net/http"
	"os"
	"time"

	"payroll/config"
	"payroll/handler"
	"payroll/routes"
	"payroll/services"
)

func main() {
	cfg := config.Load("payroll")
	ctx := context.Background()

	pool, err := services.Connect(ctx, cfg.DataServiceURL, cfg.InternalToken)
	if err != nil {
		slog.Error("dataservice connect failed", "err", err)
		os.Exit(1)
	}
	defer pool.Close()

	jwtm := services.NewManager(cfg.JWTSecret, cfg.JWTAccessTTL, cfg.JWTRefreshTTL)
	h := &handler.Handler{DB: pool}

	srv := &http.Server{
		Addr:              cfg.Addr(),
		Handler:           routes.New(h, jwtm),
		ReadHeaderTimeout: 5 * time.Second,
	}
	slog.Info("payroll listening", "addr", cfg.Addr())
	if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		slog.Error("serve failed", "err", err)
		os.Exit(1)
	}
}
