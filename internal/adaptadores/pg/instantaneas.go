package pg

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sygns13/sisventas-v2-libs-go/datos"
	"github.com/sygns13/sisventas-v2-libs-go/tenant"

	"github.com/sygns13/sisventas-v2-inventario/internal/adaptadores/pg/sqlc"
	"github.com/sygns13/sisventas-v2-inventario/internal/aplicacion"
	"github.com/sygns13/sisventas-v2-inventario/internal/dominio"
)

var _ aplicacion.Instantaneas = (*Repositorio)(nil)

// Tenants implementa aplicacion.Instantaneas (inventario_tenants(), SECURITY
// DEFINER: inventario_app no ve otros tenants). Sin tenant en el contexto.
func (r *Repositorio) Tenants(ctx context.Context) ([]uuid.UUID, error) {
	return sqlc.New(r.pool).Tenants(ctx)
}

func (r *Repositorio) ResumenProducto(ctx context.Context, producto uuid.UUID) (aplicacion.ResumenProducto, error) {
	return leer(ctx, r.pool, func(q *sqlc.Queries) (aplicacion.ResumenProducto, error) {
		f, err := q.ResumenProducto(ctx, producto)
		if err != nil {
			return aplicacion.ResumenProducto{}, err
		}
		ns, err := numerics(f.FisicoTotal)
		if err != nil {
			return aplicacion.ResumenProducto{}, err
		}
		return aplicacion.ResumenProducto{FisicoTotal: ns[0], TieneMovimientos: f.TieneMovimientos, TieneReservas: f.TieneReservas, Unidades: f.Unidades}, nil
	})
}

func (r *Repositorio) ExistenciasCongeladas(ctx context.Context, claves []aplicacion.ClaveExistencia) ([]dominio.Existencia, error) {
	return existenciasPorClave(ctx, r.pool, claves, true)
}

// EnInstantanea en REPEATABLE READ. datos.InTenantTx no permite elegir el
// aislamiento (y ya no se puede cambiar tras su primera sentencia): aquí se
// abre la transacción y se fija el tenant igual que allí.
func (r *Repositorio) EnInstantanea(ctx context.Context, fn func(tx aplicacion.TxInstantanea) error) error {
	tid, ok := tenant.From(ctx)
	if !ok {
		return datos.ErrSinTenant
	}
	return pgx.BeginTxFunc(ctx, r.pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead}, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "SELECT set_config('app.tenant_id', $1, true)", tid.String()); err != nil {
			return fmt.Errorf("pg: fijar tenant: %w", err)
		}
		return fn(&txPG{tx: tx, q: sqlc.New(tx), tenant: tid})
	})
}

func (t *txPG) EstadoYVersion(ctx context.Context) (aplicacion.EstadoInventario, int, bool, error) {
	f, err := t.q.EstadoYVersion(ctx)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", 0, false, nil
	}
	return aplicacion.EstadoInventario(f.Estado), int(f.Version), err == nil, err
}

func (t *txPG) ExistenciasDesde(ctx context.Context, desde aplicacion.ClaveExistencia, limite int) ([]dominio.Existencia, error) {
	fs, err := t.q.ExistenciasDesde(ctx, sqlc.ExistenciasDesdeParams{ProductoID: desde.ProductoID, EstablecimientoID: desde.EstablecimientoID, Limite: entero(limite)})
	return existencias(fs, err, func(x sqlc.ExistenciasDesdeRow) sqlc.ExistenciasPorClaveRow { return sqlc.ExistenciasPorClaveRow(x) })
}

func (t *txPG) LotesDesde(ctx context.Context, desde uuid.UUID, limite int) ([]dominio.Lote, error) {
	return aLotes(t.q.LotesDesde(ctx, sqlc.LotesDesdeParams{ID: desde, Limite: entero(limite)}))
}

func (t *txPG) MovimientosDesde(ctx context.Context, registrado time.Time, desde uuid.UUID, limite int) ([]aplicacion.MovimientoKardex, error) {
	return aKardex(t.q.MovimientosDesde(ctx, sqlc.MovimientosDesdeParams{RegistradoEn: registrado, ID: desde, Limite: entero(limite)}))
}

func (t *txPG) DocumentosPorID(ctx context.Context, ids []uuid.UUID) ([]dominio.Documento, error) {
	return aDocumentos(t.q.DocumentosPorIds(ctx, ids))
}
