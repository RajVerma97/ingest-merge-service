package bootstrap

import (
	"github.com/RajVerma97/golang-boilerplate/internal/config"
	"github.com/RajVerma97/golang-boilerplate/internal/logger"
)

func initLogger(cfg config.Config) error {
	return logger.Init(cfg.Environment, cfg.Logger.LogLevel, cfg.Logger.Format)
}
