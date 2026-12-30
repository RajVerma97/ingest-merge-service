package bootstrap

import (
	"github.com/RajVerma97/golang-boilerplate/internal/aco"
	"github.com/RajVerma97/golang-boilerplate/internal/idempotency"
)

type Handlers struct {
	ACO *aco.Handler
}

func (a *App) initHandlers() Handlers {
	idem := idempotency.NewService()
	acoService := aco.NewService(a.DB, idem, map[string]int{
		aco.SourceMembers: 20,
		aco.SourceClaims:  10,
		aco.SourceOutcome: 30,
	})
	return Handlers{
		ACO: aco.NewHandler(acoService),
	}
}
