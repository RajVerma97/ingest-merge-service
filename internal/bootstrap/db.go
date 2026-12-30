package bootstrap

import (
	"context"

	"github.com/RajVerma97/golang-boilerplate/internal/db"
	"github.com/RajVerma97/golang-boilerplate/internal/logger"
	"go.uber.org/zap"
)

func (a *App) initDB(ctx context.Context) error {
	logger.Info("connecting to database",
		zap.String("database", a.Config.Database.RedactedDatabaseURL()),
	)
	pool, err := db.NewPostgres(ctx, a.Config.Database)
	if err != nil {
		return err
	}
	a.DB = pool
	if err := db.Migrate(ctx, pool); err != nil {
		return err
	}
	logger.Info("migrations applied")
	return nil
}
