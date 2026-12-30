package bootstrap

import (
	"github.com/RajVerma97/golang-boilerplate/internal/golden"
	"github.com/RajVerma97/golang-boilerplate/internal/ingest"
	"github.com/RajVerma97/golang-boilerplate/internal/merge"
)

type Handlers struct {
	Ingest *ingest.Handler
	Golden *golden.Handler
}

func (a *App) initHandlers() Handlers {
	merger := merge.NewMerger(a.Config.Ingest.SourcePriority)
	ingestService := ingest.NewService(a.DB, merger, a.Config.Ingest)
	goldenService := golden.NewService(a.DB)

	return Handlers{
		Ingest: ingest.NewHandler(ingestService),
		Golden: golden.NewHandler(goldenService, ingestService),
	}
}
