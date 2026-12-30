// Package permisos: permisos del servicio y su política rol → permisos
// (politica.yaml, embebida; ADR-019).
package permisos

import (
	"embed"

	"github.com/sygns13/sisventas-v2-libs-go/auth"
)

// Permisos (07 requirements §5.1).
const (
	// Leer: existencias, lotes y movimientos (GraphQL, T8).
	Leer = "inventario:leer"
	// Movimientos: retiros, ingresos libres, ajustes, transferencias, lotes y conteo inicial.
	Movimientos = "inventario:movimientos"
)

//go:embed politica.yaml
var fsys embed.FS

// Politica carga la política embebida (pánico si el YAML es inválido: error
// de compilación del servicio, lo detecta la prueba).
func Politica() *auth.Politica { return auth.MustPolitica(fsys, "politica.yaml") }
