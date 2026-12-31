package graphqlapi

import "github.com/sygns13/sisventas-v2-inventario/internal/aplicacion"

// Resolver raíz del subgrafo (fuera de inventario.resolvers.go: gqlgen
// reescribe ese archivo). Cada consulta y cada entidad verifica
// inventario:leer; los campos de costo, inventario:costos (requirements §5.1).
type Resolver struct {
	c *aplicacion.Consultas
}
