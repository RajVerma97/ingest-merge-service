package bootstrap

import "github.com/RajVerma97/golang-boilerplate/internal/config"

func (a *App) initConfig() {
	a.Config = config.Load()
}
