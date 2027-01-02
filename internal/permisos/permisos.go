// Package permisos: permisos del servicio y su política rol → permisos
// (politica.yaml, embebida; ADR-019).
package permisos

import (
	"embed"

	"github.com/sygns13/sisventas-v2-libs-go/auth"
)

// Permisos (07 requirements §5.1).
const (
	// Leer: existencias, lotes, movimientos y conteo inicial (GraphQL).
	Leer = "inventario:leer"
	// Costos: ver el costo promedio y el de cada movimiento (GraphQL); sin él, null.
	Costos = "inventario:costos"
	// Movimientos: retiros, ingresos libres, ajustes, transferencias, lotes y conteo inicial.
	Movimientos = "inventario:movimientos"

	// Solo cuentas de servicio, en el gRPC interno (design §4.2).

	// ProductoResumen: ExistenciasYMovimientos.
	ProductoResumen = "inventario:producto-resumen"
	// Existencias: ObtenerExistencias.
	Existencias = "inventario:existencias-leer"
	// Snapshots: pedir InventarioSnapshot de tenants concretos.
	Snapshots = "inventario:snapshots"
	// SnapshotsTodos: además, pedirlo sin indicar tenants (= todos).
	SnapshotsTodos = "inventario:snapshots-todos"
)

// RolReportes: sin ningún establecimiento asignado, lee todos (H-INV-11, R684).
const RolReportes = "reportes-lectura"

//go:embed politica.yaml
var fsys embed.FS

// Politica carga la política embebida (pánico si el YAML es inválido: error
// de compilación del servicio, lo detecta la prueba).
func Politica() *auth.Politica { return auth.MustPolitica(fsys, "politica.yaml") }
