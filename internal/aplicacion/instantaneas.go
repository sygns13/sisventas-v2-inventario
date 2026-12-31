package aplicacion

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"

	"github.com/sygns13/sisventas-v2-libs-go/tenant"

	"github.com/sygns13/sisventas-v2-inventario/internal/dominio"
)

const (
	// MaxClavesLote: existencias por llamada del gRPC (contrato).
	MaxClavesLote = 500

	// lecturaSnapshot: filas que se leen de la BD por vez.
	lecturaSnapshot = 1000
	// maxBytesPagina: tamaño de los elementos de una página, en JSON compacto.
	// NATS acepta mensajes de 1 MB con cabeceras; el sobre y los espacios que
	// jsonb agrega al payload del outbox suman cerca de un 10 %.
	maxBytesPagina = 800 << 10
)

var errSinEstado = errors.New("aplicacion: la empresa no tiene estado de inventario")

// Instantaneas: lecturas del gRPC interno (design §4.2).
type Instantaneas interface {
	// Tenants que conoce Inventario, de todas las empresas.
	Tenants(ctx context.Context) ([]uuid.UUID, error)
	ResumenProducto(ctx context.Context, producto uuid.UUID) (ResumenProducto, error)
	// ExistenciasCongeladas: como Lecturas.Existencias, también con el módulo
	// apagado.
	ExistenciasCongeladas(ctx context.Context, claves []ClaveExistencia) ([]dominio.Existencia, error)
	// EnInstantanea ejecuta fn en una transacción del tenant del contexto en la
	// que todas las lecturas ven el mismo estado (REPEATABLE READ): commit si
	// devuelve nil, rollback si no.
	EnInstantanea(ctx context.Context, fn func(tx TxInstantanea) error) error
}

// TxInstantanea: lo que se lee, y se publica, dentro de EnInstantanea. Los
// …Desde devuelven los siguientes al último leído, en orden de su clave.
type TxInstantanea interface {
	// EstadoYVersion del inventario; ok es false si el tenant no tiene.
	EstadoYVersion(ctx context.Context) (e EstadoInventario, version int, ok bool, err error)
	ExistenciasDesde(ctx context.Context, desde ClaveExistencia, limite int) ([]dominio.Existencia, error)
	LotesDesde(ctx context.Context, desde uuid.UUID, limite int) ([]dominio.Lote, error)
	// MovimientosDesde por hora de registro e id.
	MovimientosDesde(ctx context.Context, registrado time.Time, desde uuid.UUID, limite int) ([]MovimientoKardex, error)
	// DocumentosPorID, sin movimientos.
	DocumentosPorID(ctx context.Context, ids []uuid.UUID) ([]dominio.Documento, error)
	Publicar(ctx context.Context, evs ...Evento) error
}

// ResumenProducto en todos los establecimientos (CAT-R7).
type ResumenProducto struct {
	FisicoTotal                     dominio.Decimal
	TieneMovimientos, TieneReservas bool
	Unidades                        []uuid.UUID // con algún movimiento
}

// Internas: casos de uso del gRPC interno.
type Internas struct {
	repo    Instantaneas
	nuevoID func() (uuid.UUID, error)
}

// NuevasInternas crea los casos de uso.
func NuevasInternas(repo Instantaneas) *Internas { return &Internas{repo: repo, nuevoID: uuid.NewV7} }

// ExistenciasYMovimientos resume el producto; uno que no se conoce, en cero.
func (i *Internas) ExistenciasYMovimientos(ctx context.Context, producto uuid.UUID) (ResumenProducto, error) {
	return i.repo.ResumenProducto(ctx, producto)
}

// Existencias pedidas; las que no existen se omiten. El llamador acota claves
// a MaxClavesLote.
func (i *Internas) Existencias(ctx context.Context, claves []ClaveExistencia) ([]dominio.Existencia, error) {
	return i.repo.ExistenciasCongeladas(ctx, claves)
}

// SolicitarSnapshots encola las páginas de InventarioSnapshot de cada tenant:
// los de tenants o, vacío, todos. Un tenant desconocido →
// dominio.ErrNoEncontrado sin encolar nada. Cada tenant va en su propia
// transacción (todas sus páginas o ninguna). Devuelve los eventos encolados.
func (i *Internas) SolicitarSnapshots(ctx context.Context, tenants []uuid.UUID) (int, error) {
	todos, err := i.repo.Tenants(ctx)
	if err != nil {
		return 0, err
	}
	if len(tenants) == 0 {
		tenants = todos
	}
	pedidos := make([]uuid.UUID, 0, len(tenants))
	for _, t := range tenants {
		if !slices.Contains(todos, t) {
			return 0, fmt.Errorf("tenant %s: %w", t, dominio.ErrNoEncontrado)
		}
		if !slices.Contains(pedidos, t) {
			pedidos = append(pedidos, t)
		}
	}
	total := 0
	for _, t := range pedidos {
		n, err := i.snapshot(tenant.With(ctx, t))
		if err != nil {
			return total, fmt.Errorf("snapshot del tenant %s: %w", t, err)
		}
		total += n
	}
	return total, nil
}

// paginaSnapshot: data de InventarioSnapshot.
type paginaSnapshot struct {
	SnapshotID       uuid.UUID         `json:"snapshotId"`
	Pagina           int               `json:"pagina"`
	Ultima           bool              `json:"ultima"`
	Estado           EstadoInventario  `json:"estado"`
	EstadoVersion    int               `json:"estadoVersion"`
	Existencias      []ExistenciaVista `json:"existencias"`
	Lotes            []LoteVista       `json:"lotes"`
	Documentos       []*DocumentoVista `json:"documentos"`
	MovimientosHasta *time.Time        `json:"movimientosHasta"`
}

// escritor arma las páginas y publica cada una al llenarse: nunca hay más de
// una en memoria.
type escritor struct {
	tx    TxInstantanea
	pag   paginaSnapshot
	bytes int
}

func (e *escritor) limpiar() {
	e.pag.Existencias, e.pag.Lotes, e.pag.Documentos, e.pag.MovimientosHasta = []ExistenciaVista{}, []LoteVista{}, []*DocumentoVista{}, nil
	e.bytes = 0
}

func (e *escritor) publicar(ctx context.Context, ultima bool) error {
	e.pag.Pagina++
	e.pag.Ultima = ultima
	err := e.tx.Publicar(ctx, Evento{Tipo: TipoInventarioSnapshot, Agregado: e.pag.SnapshotID, Version: int64(e.pag.Pagina), Data: e.pag})
	e.limpiar()
	return err
}

// caber cierra antes la página si v no cabe.
func (e *escritor) caber(ctx context.Context, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return fmt.Errorf("aplicacion: serializar snapshot: %w", err)
	}
	if e.bytes > 0 && e.bytes+len(b) > maxBytesPagina {
		if err := e.publicar(ctx, false); err != nil {
			return err
		}
	}
	e.bytes += len(b) + 1 // la coma
	return nil
}

// movimiento lo agrega a su documento, que se repite en la página siguiente si
// no cabe entero (contrato).
func (e *escritor) movimiento(ctx context.Context, d dominio.Documento, m dominio.Movimiento) error {
	d.Movimientos = []dominio.Movimiento{m}
	v := VistaDocumento(d)
	if err := e.caber(ctx, v); err != nil {
		return err
	}
	if n := len(e.pag.Documentos); n > 0 && e.pag.Documentos[n-1].ID == d.ID {
		e.pag.Documentos[n-1].Movimientos = append(e.pag.Documentos[n-1].Movimientos, v.Movimientos...)
	} else {
		e.pag.Documentos = append(e.pag.Documentos, &v)
	}
	e.pag.MovimientosHasta = &m.RegistradoEn
	return nil
}

func (i *Internas) snapshot(ctx context.Context) (paginas int, err error) {
	id, err := i.nuevoID()
	if err != nil {
		return 0, fmt.Errorf("aplicacion: generar id: %w", err)
	}
	err = i.repo.EnInstantanea(ctx, func(tx TxInstantanea) error {
		estado, version, ok, err := tx.EstadoYVersion(ctx)
		if err != nil {
			return err
		}
		if !ok {
			return errSinEstado
		}
		e := &escritor{tx: tx, pag: paginaSnapshot{SnapshotID: id, Estado: estado, EstadoVersion: version}}
		e.limpiar()
		if err := e.existencias(ctx); err != nil {
			return err
		}
		if err := e.lotes(ctx); err != nil {
			return err
		}
		if err := e.kardex(ctx); err != nil {
			return err
		}
		err = e.publicar(ctx, true)
		paginas = e.pag.Pagina
		return err
	})
	return paginas, err
}

func (e *escritor) existencias(ctx context.Context) error {
	for desde := (ClaveExistencia{}); ; {
		es, err := e.tx.ExistenciasDesde(ctx, desde, lecturaSnapshot)
		if err != nil {
			return err
		}
		for _, x := range es {
			v := VistaExistencia(x)
			if err := e.caber(ctx, v); err != nil {
				return err
			}
			e.pag.Existencias = append(e.pag.Existencias, v)
			desde = ClaveExistencia{ProductoID: x.ProductoID, EstablecimientoID: x.EstablecimientoID}
		}
		if len(es) < lecturaSnapshot {
			return nil
		}
	}
}

func (e *escritor) lotes(ctx context.Context) error {
	for desde := uuid.Nil; ; {
		ls, err := e.tx.LotesDesde(ctx, desde, lecturaSnapshot)
		if err != nil {
			return err
		}
		for _, l := range ls {
			v := VistaLote(l)
			if err := e.caber(ctx, v); err != nil {
				return err
			}
			e.pag.Lotes = append(e.pag.Lotes, v)
			desde = l.ID
		}
		if len(ls) < lecturaSnapshot {
			return nil
		}
	}
}

func (e *escritor) kardex(ctx context.Context) error {
	var registrado time.Time
	for desde := uuid.Nil; ; {
		ms, err := e.tx.MovimientosDesde(ctx, registrado, desde, lecturaSnapshot)
		if err != nil || len(ms) == 0 {
			return err
		}
		ids := make([]uuid.UUID, 0, len(ms))
		for _, m := range ms {
			ids = append(ids, m.DocumentoID)
		}
		slices.SortFunc(ids, func(a, b uuid.UUID) int { return slices.Compare(a[:], b[:]) })
		ds, err := e.tx.DocumentosPorID(ctx, slices.Compact(ids))
		if err != nil {
			return err
		}
		docs := make(map[uuid.UUID]dominio.Documento, len(ds))
		for _, d := range ds {
			docs[d.ID] = d
		}
		for _, m := range ms {
			d, ok := docs[m.DocumentoID]
			if !ok {
				return fmt.Errorf("aplicacion: el movimiento %s no tiene documento", m.ID)
			}
			if err := e.movimiento(ctx, d, m.Movimiento); err != nil {
				return err
			}
			registrado, desde = m.RegistradoEn, m.ID
		}
		if len(ms) < lecturaSnapshot {
			return nil
		}
	}
}
