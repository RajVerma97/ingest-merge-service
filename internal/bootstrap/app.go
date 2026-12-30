package bootstrap

import (
	"context"
	"fmt"
	"time"

	"github.com/RajVerma97/golang-boilerplate/internal/config"
	"github.com/RajVerma97/golang-boilerplate/internal/logger"
	"github.com/RajVerma97/golang-boilerplate/internal/tracing"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.uber.org/zap"
)

type App struct {
	Config          config.Config
	DB              *pgxpool.Pool
	shutdownTracing func(context.Context) error
}

func New(ctx context.Context) (*App, error) {
	app := &App{}
	app.initConfig()

	if err := initLogger(app.Config); err != nil {
		return nil, fmt.Errorf("init logger: %w", err)
	}

	shutdownTracing, err := tracing.Init(ctx, tracing.Config{
		ServiceName: app.Config.Tracing.ServiceName,
		Endpoint:    app.Config.Tracing.OTLPEndpoint,
		SampleRatio: app.Config.Tracing.SampleRatio,
		Disabled:    app.Config.Tracing.Disabled,
	})
	if err != nil {
		return nil, fmt.Errorf("init tracing: %w", err)
	}
	app.shutdownTracing = shutdownTracing
	logger.Info("tracing configured",
		zap.String("service_name", app.Config.Tracing.ServiceName),
		zap.String("otlp_endpoint", app.Config.Tracing.OTLPEndpoint),
		zap.Bool("export_enabled", app.Config.Tracing.OTLPEndpoint != "" && !app.Config.Tracing.Disabled),
		zap.Bool("sdk_disabled", app.Config.Tracing.Disabled),
		zap.Float64("sample_ratio", app.Config.Tracing.SampleRatio),
	)

	if err := app.initDB(ctx); err != nil {
		_ = shutdownTracing(context.Background())
		return nil, fmt.Errorf("init database: %w", err)
	}

	return app, nil
}

func (a *App) Close() {
	if a.DB != nil {
		a.DB.Close()
	}
	if a.shutdownTracing != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		if err := a.shutdownTracing(ctx); err != nil {
			logger.Error("tracing shutdown failed", err)
		}
		cancel()
	}
	logger.Sync()
}
