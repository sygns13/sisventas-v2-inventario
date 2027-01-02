package pg

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/metric"

	"github.com/sygns13/sisventas-v2-libs-go/datos"
	"github.com/sygns13/sisventas-v2-libs-go/eventos"
	"github.com/sygns13/sisventas-v2-libs-go/tenant"

	"github.com/sygns13/sisventas-v2-inventario/internal/adaptadores/pg/sqlc"
	"github.com/sygns13/sisventas-v2-inventario/internal/aplicacion"
	"github.com/sygns13/sisventas-v2-inventario/internal/dominio"
)

// Códigos SQLSTATE que se reintentan (INV-NF3).
const (
	codSerializacion = "40001"
	codDeadlock      = "40P01"

	maxIntentos   = 4
	esperaInicial = 20 * time.Millisecond
)

// mDeadlocks: inventario_deadlocks_total en Prometheus (design §7).
var mDeadlocks, _ = otel.Meter("github.com/sygns13/sisventas-v2-inventario/pg").Int64Counter(
	"inventario.deadlocks", metric.WithDescription("Transacciones abortadas por deadlock o serialización, reintentadas o no (INV-NF3)"))

// Repositorio implementa aplicacion.Repositorio sobre el pool del rol
// inventario_app (RLS por tenant).
type Repositorio struct {
	pool *pgxpool.Pool
}

// NuevoRepositorio crea el repositorio.
func NuevoRepositorio(pool *pgxpool.Pool) *Repositorio { return &Repositorio{pool: pool} }

var _ aplicacion.Repositorio = (*Repositorio)(nil)

// EnTx abre una transacción del tenant del contexto (datos.InTenantTx) y la
// repite, con espera, ante un deadlock o un conflicto de serialización.
func (r *Repositorio) EnTx(ctx context.Context, fn func(tx aplicacion.Tx) error) error {
	tid, ok := tenant.From(ctx)
	if !ok {
		return datos.ErrSinTenant
	}
	espera := esperaInicial
	for intento := 1; ; intento++ {
		err := datos.InTenantTx(ctx, r.pool, func(tx pgx.Tx) error {
			return fn(&txPG{tx: tx, q: sqlc.New(tx), tenant: tid})
		})
		if !conflicto(ctx, err) || intento == maxIntentos {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(espera):
		}
		espera *= 2
	}
}

// conflicto: deadlock o serialización; los cuenta.
func conflicto(ctx context.Context, err error) bool {
	if !datos.EsCodigo(err, codSerializacion) && !datos.EsCodigo(err, codDeadlock) {
		return false
	}
	mDeadlocks.Add(ctx, 1)
	return true
}

// EnTxDeEvento corre fn en la transacción en la que se procesa un evento
// (eventos.Consume: inbox + efecto + outbox). No la repite: ante un conflicto
// el evento se vuelve a entregar.
func EnTxDeEvento(ctx context.Context, tx pgx.Tx, tid uuid.UUID, fn func(tx aplicacion.Tx) error) error {
	err := fn(&txPG{tx: tx, q: sqlc.New(tx), tenant: tid})
	conflicto(ctx, err)
	return err
}

type txPG struct {
	tx     pgx.Tx
	q      *sqlc.Queries
	tenant uuid.UUID
}

var _ aplicacion.Tx = (*txPG)(nil)

func (t *txPG) AsignacionDe(ctx context.Context, usuario string) (aplicacion.Asignacion, error) {
	return asignacion(ctx, t.q, usuario)
}

func asignacion(ctx context.Context, q *sqlc.Queries, usuario string) (aplicacion.Asignacion, error) {
	f, err := q.AsignacionDeUsuario(ctx, usuario)
	if errors.Is(err, pgx.ErrNoRows) {
		return aplicacion.Asignacion{}, dominio.ErrSinPerfil
	}
	return aplicacion.Asignacion{Todos: f.TodosEstablecimientos, Establecimientos: f.Establecimientos}, err
}

func (t *txPG) EstablecimientosDeLotes(ctx context.Context, lotes []uuid.UUID) ([]uuid.UUID, error) {
	return t.q.EstablecimientosDeLotes(ctx, lotes)
}

func (t *txPG) EstablecimientoActivo(ctx context.Context, id uuid.UUID) (activo, existe bool, err error) {
	activo, err = t.q.EstablecimientoActivo(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, false, nil
	}
	return activo, err == nil, err
}

func (t *txPG) Productos(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]dominio.Producto, error) {
	ps, err := t.q.Productos(ctx, ids)
	if err != nil {
		return nil, err
	}
	us, err := t.q.UnidadesDeProductos(ctx, ids)
	if err != nil {
		return nil, err
	}
	unidades := make(map[uuid.UUID][]dominio.Unidad, len(ps))
	for _, u := range us {
		f, err := numerics(u.Factor)
		if err != nil {
			return nil, err
		}
		unidades[u.ProductoID] = append(unidades[u.ProductoID], dominio.Unidad{ID: u.ID, Abreviatura: u.Abreviatura, CodigoSunat: u.CodigoSunat, Factor: f[0], EsBase: u.EsBase})
	}
	out := make(map[uuid.UUID]dominio.Producto, len(ps))
	for _, p := range ps {
		minimo, err := deNumeric(p.StockMinimo)
		if err != nil {
			return nil, err
		}
		out[p.ID] = dominio.Producto{ID: p.ID, Codigo: p.Codigo, Nombre: p.Nombre, ControlaLotes: p.ControlaLotes, Minimo: minimo, Unidades: unidades[p.ID]}
	}
	return out, nil
}

func (t *txPG) Ahora(ctx context.Context) (time.Time, error) {
	ts, err := t.q.Ahora(ctx)
	return ts.UTC(), err
}

func (t *txPG) CrearExistencias(ctx context.Context, establecimiento uuid.UUID, productos []uuid.UUID) error {
	return t.q.CrearExistencias(ctx, sqlc.CrearExistenciasParams{TenantID: t.tenant, EstablecimientoID: establecimiento, Productos: productos})
}

func (t *txPG) ExistenciasParaActualizar(ctx context.Context, establecimiento uuid.UUID, productos []uuid.UUID) ([]dominio.Existencia, error) {
	fs, err := t.q.ExistenciasParaActualizar(ctx, sqlc.ExistenciasParaActualizarParams{EstablecimientoID: establecimiento, Productos: productos})
	if err != nil {
		return nil, err
	}
	out := make([]dominio.Existencia, 0, len(fs))
	for _, f := range fs {
		ns, err := numerics(f.Fisico, f.Reservado)
		if err != nil {
			return nil, err
		}
		costo, err := deNumeric(f.CostoPromedio)
		if err != nil {
			return nil, err
		}
		out = append(out, dominio.Existencia{
			ProductoID: f.ProductoID, EstablecimientoID: establecimiento, Fisico: ns[0], Reservado: ns[1], CostoPromedio: costo, Version: f.Version,
		})
	}
	return out, nil
}

func (t *txPG) LotesParaActualizar(ctx context.Context, establecimiento uuid.UUID, ids, elegir []uuid.UUID) ([]dominio.Lote, error) {
	return aLotes(t.q.LotesParaActualizar(ctx, sqlc.LotesParaActualizarParams{Ids: ids, EstablecimientoID: establecimiento, Elegir: elegir}))
}

func (t *txPG) MayorOrden(ctx context.Context, establecimiento uuid.UUID, productos []uuid.UUID) (map[uuid.UUID]int, error) {
	fs, err := t.q.MayorOrden(ctx, sqlc.MayorOrdenParams{EstablecimientoID: establecimiento, Productos: productos})
	out := make(map[uuid.UUID]int, len(fs))
	for _, f := range fs {
		out[f.ProductoID] = int(f.Orden)
	}
	return out, err
}

func (t *txPG) CodigosLoteEnUso(ctx context.Context, establecimiento uuid.UUID, codigos []aplicacion.CodigoLote, excluir uuid.UUID) (map[aplicacion.CodigoLote]bool, error) {
	b, err := json.Marshal(codigos)
	if err != nil {
		return nil, err
	}
	fs, err := t.q.CodigosLoteEnUso(ctx, sqlc.CodigosLoteEnUsoParams{Codigos: b, EstablecimientoID: establecimiento, Excluir: excluir})
	out := make(map[aplicacion.CodigoLote]bool, len(fs))
	for _, f := range fs {
		out[aplicacion.CodigoLote{ProductoID: f.ProductoID, Codigo: f.Codigo}] = true
	}
	return out, err
}

func (t *txPG) LoteParaActualizar(ctx context.Context, id uuid.UUID) (dominio.Lote, error) {
	f, err := t.q.LoteParaActualizar(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return dominio.Lote{}, dominio.ErrNoEncontrado
	}
	if err != nil {
		return dominio.Lote{}, err
	}
	return aLote(f)
}

func (t *txPG) LotesActivosParaActualizar(ctx context.Context, establecimiento, producto uuid.UUID) ([]dominio.Lote, error) {
	return aLotes(t.q.LotesActivosParaActualizar(ctx, sqlc.LotesActivosParaActualizarParams{EstablecimientoID: establecimiento, ProductoID: producto}))
}

func aLotes(fs []sqlc.Lote, err error) ([]dominio.Lote, error) {
	if err != nil {
		return nil, err
	}
	out := make([]dominio.Lote, 0, len(fs))
	for _, f := range fs {
		l, err := aLote(f)
		if err != nil {
			return nil, err
		}
		out = append(out, l)
	}
	return out, nil
}

func aLote(f sqlc.Lote) (dominio.Lote, error) {
	ns, err := numerics(f.Fisico, f.Reservado)
	if err != nil {
		return dominio.Lote{}, err
	}
	return dominio.Lote{
		ID: f.ID, ProductoID: f.ProductoID, EstablecimientoID: f.EstablecimientoID, Codigo: f.Codigo,
		FechaIngreso: *deFecha(f.FechaIngreso), FechaVencimiento: deFecha(f.FechaVencimiento),
		Fisico: ns[0], Reservado: ns[1], Orden: int(f.Orden), Activo: f.Activo, Version: int(f.Version),
	}, nil
}

func filasLote(ls []dominio.Lote) ([]byte, error) {
	fs := make([]filaLote, 0, len(ls))
	for _, l := range ls {
		fs = append(fs, filaLote{
			ID: l.ID, ProductoID: l.ProductoID, EstablecimientoID: l.EstablecimientoID, Codigo: l.Codigo, FechaIngreso: l.FechaIngreso,
			FechaVencimiento: l.FechaVencimiento, Fisico: l.Fisico.String(), Reservado: l.Reservado.String(), Orden: l.Orden, Activo: l.Activo, Version: l.Version,
		})
	}
	return json.Marshal(fs)
}

func (t *txPG) InsertarLotes(ctx context.Context, ls []dominio.Lote) error {
	b, err := filasLote(ls)
	if err != nil {
		return err
	}
	return unicidad(t.q.InsertarLotes(ctx, sqlc.InsertarLotesParams{TenantID: t.tenant, Lotes: b}))
}

func (t *txPG) GuardarLotes(ctx context.Context, ls []dominio.Lote) error {
	b, err := filasLote(ls)
	if err != nil {
		return err
	}
	return filas(len(ls), "lotes")(t.q.GuardarLotes(ctx, b))
}

func (t *txPG) GuardarExistencias(ctx context.Context, es []dominio.Existencia) error {
	fs := make([]filaExistencia, 0, len(es))
	for _, e := range es {
		fs = append(fs, filaExistencia{
			ProductoID: e.ProductoID, EstablecimientoID: e.EstablecimientoID, Fisico: e.Fisico.String(), Reservado: e.Reservado.String(),
			CostoPromedio: decimal(e.CostoPromedio), Version: e.Version,
		})
	}
	b, err := json.Marshal(fs)
	if err != nil {
		return err
	}
	return filas(len(es), "existencias")(t.q.GuardarExistencias(ctx, b))
}

func (t *txPG) InsertarDocumento(ctx context.Context, d dominio.Documento) error {
	guia, err := aGuia(d.Guia)
	if err != nil {
		return err
	}
	p := sqlc.InsertarDocumentoParams{
		ID: d.ID, TenantID: t.tenant, Tipo: string(d.Tipo), EstablecimientoID: d.EstablecimientoID,
		EstablecimientoDestinoID: aUUID(d.DestinoID), Guia: guia, MotivoCodigo: oNulo(d.MotivoCodigo),
		Motivo: aTexto(d.Motivo), EsConteoInicial: d.EsConteoInicial, CreadoPor: oNulo(d.CreadoPor), CreadoEn: d.CreadoEn,
	}
	if r := d.Referencia; r != nil {
		p.ReferenciaTipo, p.ReferenciaID, p.ReferenciaNumero = texto(r.Tipo), texto(r.ID), oNulo(r.Numero)
		p.RecepcionID = aUUID(r.RecepcionID)
	}
	err = t.q.InsertarDocumento(ctx, p)
	if err != nil || len(d.Movimientos) == 0 {
		return err
	}
	fs := make([]filaMovimiento, 0, len(d.Movimientos))
	for _, m := range d.Movimientos {
		f := filaMovimiento{
			ID: m.ID, Tipo: string(m.Tipo), ProductoID: m.ProductoID, EstablecimientoID: m.EstablecimientoID, LoteID: m.LoteID,
			Cantidad: m.Cantidad.String(), Saldo: m.Saldo.String(), Costo: decimal(m.Costo), Promedio: decimal(m.PromedioResultante),
		}
		if o := m.Origen; o != nil {
			f.UnidadOrigenID, f.CantidadOrigen, f.Factor = &o.UnidadID, new(o.Cantidad.String()), new(o.Factor.String())
		}
		fs = append(fs, f)
	}
	b, err := json.Marshal(fs)
	if err != nil {
		return err
	}
	fecha, err := aFecha(dominio.FechaLima(d.CreadoEn))
	if err != nil {
		return err
	}
	return t.q.InsertarMovimientos(ctx, sqlc.InsertarMovimientosParams{
		TenantID: t.tenant, DocumentoID: d.ID, FechaNegocio: fecha, RegistradoEn: d.CreadoEn, Movimientos: b,
	})
}

func (t *txPG) Publicar(ctx context.Context, evs ...aplicacion.Evento) error {
	lote := make([]eventos.Event, 0, len(evs))
	for _, e := range evs {
		ev, err := eventos.Nuevo(e.Tipo, e.Agregado, e.Version, e.Data)
		if err != nil {
			return err
		}
		lote = append(lote, ev)
	}
	return eventos.EnqueueLote(ctx, t.tx, lote)
}

// unicidad: segunda barrera del código de lote; cubre una carrera entre dos
// cambios.
func unicidad(err error) error {
	var pe *pgconn.PgError
	if errors.As(err, &pe) && pe.Code == datos.CodigoUnico && pe.ConstraintName == "lotes_codigo" {
		return dominio.Validacion("codigo", aplicacion.MsgCodigoLoteDuplicado)
	}
	return err
}

// filas exige que el UPDATE haya tocado todas las filas (están bloqueadas).
func filas(esperadas int, tabla string) func(int64, error) error {
	return func(n int64, err error) error {
		if err == nil && n != int64(esperadas) {
			err = fmt.Errorf("pg: se actualizaron %d filas de %s, se esperaban %d", n, tabla, esperadas)
		}
		return unicidad(err)
	}
}
