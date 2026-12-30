package main

import (
	"net/http"
	"os"

	"github.com/RajVerma97/golang-boilerplate/internal/fakesource"
	"github.com/RajVerma97/golang-boilerplate/internal/helpers"
	"github.com/RajVerma97/golang-boilerplate/internal/logger"
	"go.uber.org/zap"
)

func main() {
	port := helpers.GetEnv("FAKE_SOURCE_PORT", "8090")
	if err := logger.Init(logger.EnvDevelopment, logger.LevelInfo, logger.FormatConsole); err != nil {
		panic(err)
	}
	defer logger.Sync()

	handler := fakesource.NewHandler(fakesource.Options{Flaky: true, PageSize: 3})
	srv := &http.Server{Addr: ":" + port, Handler: handler}
	logger.Info("fake source listening", zap.String("port", port))
	if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		logger.Error("fake source failed", err)
		os.Exit(1)
	}
}
