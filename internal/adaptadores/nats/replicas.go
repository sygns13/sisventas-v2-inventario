// Package nats: consumidores JetStream del servicio.
package nats

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sygns13/sisventas-v2-libs-go/eventos"

	"github.com/sygns13/sisventas-v2-inventario/internal/adaptadores/pg"
	"github.com/sygns13/sisventas-v2-inventario/internal/adaptadores/pg/sqlc"
	"github.com/sygns13/sisventas-v2-inventario/internal/aplicacion"
)

const (
	// StreamCatalogo y StreamOrganizacion de JetStream (plataforma/nats/streams).
	StreamCatalogo     = "CATALOGO"
	StreamOrganizacion = "ORGANIZACION"
	// DurableCatalogo y DurableOrganizacion: consumidores de las réplicas
	// (inbox y sv.dlq.<durable>).
	DurableCatalogo     = "inventario-catalogo"
	DurableOrganizacion = "inventario-organizacion"
)

// Eventos que se consumen. UnidadVentaProductoActualizada no hace falta:
// Catálogo publica ProductoActualizado, con las unidades, en la misma versión.
const (
	TipoProductoRegistrado   = "pe.sisventas.catalogo.ProductoRegistrado.v1"
	TipoProductoActualizado  = "pe.sisventas.catalogo.ProductoActualizado.v1"
	TipoProductoBaja         = "pe.sisventas.catalogo.ProductoDadoDeBaja.v1"
	TipoCatalogoSnapshot     = "pe.sisventas.catalogo.CatalogoSnapshot.v1"
	TipoEstablecimiento      = "pe.sisventas.organizacion.EstablecimientoActualizado.v1"
	TipoModulos              = "pe.sisventas.organizacion.ModulosEmpresaActualizados.v1"
	TipoUsuarioRegistrado    = "pe.sisventas.organizacion.UsuarioEmpresaRegistrado.v1"
	TipoUsuarioActualizado   = "pe.sisventas.organizacion.UsuarioEmpresaActualizado.v1"
	TipoUsuarioDesactivado   = "pe.sisventas.organizacion.UsuarioEmpresaDesactivado.v1"
	TipoOrganizacionSnapshot = "pe.sisventas.organizacion.OrganizacionSnapshot.v1"
)

// Lo que Inventario guarda de cada entidad. Punteros: distinguir "falta" de
// false o cero; un campo ausente es un evento inválido, no un valor vacío.
type producto struct {
	ID            uuid.UUID  `json:"id"`
	Codigo        string     `json:"codigo"`
	Nombre        string     `json:"nombre"`
	ControlaLotes *bool      `json:"controlaLotes"`
	StockMinimo   *string    `json:"stockMinimo"`
	CategoriaID   uuid.UUID  `json:"categoriaId"`
	MarcaID       *uuid.UUID `json:"marcaId"`
	Activo        *bool      `json:"activo"`
	Version       int32      `json:"version"`
	Unidades      []unidad   `json:"unidades"`
}

type unidad struct {
	ID          uuid.UUID `json:"id"`
	Nombre      string    `json:"nombre"`
	Abreviatura string    `json:"abreviatura"`
	CodigoSunat string    `json:"codigoUnidadSunat"`
	Factor      string    `json:"factor"`
	EsBase      *bool     `json:"esBase"`
	Activo      *bool     `json:"activo"`
}

type establecimiento struct {
	ID          uuid.UUID `json:"id"`
	Codigo      string    `json:"codigo"`
	CodigoSunat string    `json:"codigoSunat"`
	Nombre      string    `json:"nombre"`
	Direccion   string    `json:"direccion"`
	Ubigeo      string    `json:"ubigeo"`
	EsAlmacen   *bool     `json:"esAlmacen"`
	Activo      *bool     `json:"activo"`
	Version     int32     `json:"version"`
}

type modulos struct {
	Inventario  *bool `json:"inventario"`
	Facturacion *bool `json:"facturacionElectronica"`
	Version     int32 `json:"version"`
}

// usuario: solo sus establecimientos (H-INV-11). Ni nombres ni roles: los roles
// salen del token.
type usuario struct {
	ID               uuid.UUID    `json:"usuarioId"`
	Todos            *bool        `json:"todosEstablecimientos"`
	Establecimientos *[]uuid.UUID `json:"establecimientoIds"`
	Estado           string       `json:"estado"`
	Version          int32        `json:"version"`
}

// estadosUsuario del contrato. Solo INVITADO y ACTIVO operan, igual que en
// misEstablecimientos de Organización.
var estadosUsuario = []string{"PENDIENTE_IDP", "INVITADO", "ACTIVO", "INACTIVO", "FALLIDO"}

// decimal del contrato: hasta 12 enteros y 6 decimales (ADR-013). Se revisa
// aquí para que un valor malo vaya a la DLQ y no se reintente.
var (
	decimal = regexp.MustCompile(`^(0|[1-9][0-9]{0,11})(\.[0-9]{1,6})?$`)
	cero    = regexp.MustCompile(`^0(\.0+)?$`)
)

func (p producto) validar() error {
	switch {
	case p.ID == uuid.Nil || p.CategoriaID == uuid.Nil || p.Codigo == "" || p.Nombre == "":
		return errors.New("producto sin id, categoriaId, codigo o nombre")
	case p.ControlaLotes == nil || p.Activo == nil || p.Version < 1:
		return fmt.Errorf("producto %s sin controlaLotes, activo o version", p.ID)
	case p.StockMinimo != nil && !decimal.MatchString(*p.StockMinimo):
		return fmt.Errorf("producto %s: stockMinimo %q", p.ID, *p.StockMinimo)
	}
	bases := 0
	for _, u := range p.Unidades {
		if u.ID == uuid.Nil || u.Nombre == "" || u.Abreviatura == "" || u.CodigoSunat == "" || u.EsBase == nil || u.Activo == nil {
			return fmt.Errorf("producto %s: unidad %s incompleta", p.ID, u.ID)
		}
		if !decimal.MatchString(u.Factor) || cero.MatchString(u.Factor) {
			return fmt.Errorf("producto %s: unidad %s con factor %q", p.ID, u.ID, u.Factor)
		}
		if *u.EsBase {
			bases++
		}
	}
	if bases != 1 {
		return fmt.Errorf("producto %s con %d unidades base", p.ID, bases)
	}
	return nil
}

func (e establecimiento) validar() error {
	if e.ID == uuid.Nil || e.Codigo == "" || e.CodigoSunat == "" || e.Nombre == "" || e.Direccion == "" || e.Ubigeo == "" ||
		e.EsAlmacen == nil || e.Activo == nil || e.Version < 1 {
		return fmt.Errorf("establecimiento %s incompleto", e.ID)
	}
	return nil
}

func (u usuario) validar() error {
	switch {
	case u.ID == uuid.Nil || u.Todos == nil || u.Establecimientos == nil || u.Version < 1:
		return fmt.Errorf("usuario %s sin usuarioId, todosEstablecimientos, establecimientoIds o version", u.ID)
	case !slices.Contains(estadosUsuario, u.Estado):
		return fmt.Errorf("usuario %s: estado %q", u.ID, u.Estado)
	case slices.Contains(*u.Establecimientos, uuid.Nil):
		return fmt.Errorf("usuario %s: establecimiento sin id", u.ID)
	}
	return nil
}

// Catalogo guarda los productos con sus unidades. Descarta lo que no es más
// nuevo que lo guardado (R82).
func Catalogo(ctx context.Context, tx pgx.Tx, e eventos.Event) error {
	switch e.Type {
	case TipoProductoRegistrado, TipoProductoActualizado, TipoProductoBaja:
		var p producto
		if err := decodificar(e, &p); err != nil {
			return err
		}
		return guardarProductos(ctx, tx, e, []producto{p})
	case TipoCatalogoSnapshot:
		var d struct {
			Productos *[]producto `json:"productos"`
		}
		if err := decodificar(e, &d); err != nil {
			return err
		}
		if d.Productos == nil {
			return eventos.Permanente(fmt.Errorf("%s sin productos", e.Type))
		}
		return guardarProductos(ctx, tx, e, *d.Productos)
	}
	return eventos.Permanente(fmt.Errorf("tipo inesperado %s", e.Type))
}

// Organizacion guarda los establecimientos, los asignados a cada usuario
// (H-INV-11), el estado del módulo Inventario del tenant (H-INV-09, ADR-014) y
// si factura electrónicamente (H-INV-06).
func Organizacion(ctx context.Context, tx pgx.Tx, e eventos.Event) error {
	switch e.Type {
	case TipoEstablecimiento:
		var est establecimiento
		if err := decodificar(e, &est); err != nil {
			return err
		}
		return guardarEstablecimientos(ctx, tx, e, []establecimiento{est})
	case TipoUsuarioRegistrado, TipoUsuarioActualizado, TipoUsuarioDesactivado:
		var u usuario
		if err := decodificar(e, &u); err != nil {
			return err
		}
		return guardarUsuarios(ctx, tx, e, []usuario{u})
	case TipoModulos:
		var d struct {
			Modulos               *modulos `json:"modulos"`
			RequiereAjusteInicial *bool    `json:"requiereAjusteInicial"`
		}
		if err := decodificar(e, &d); err != nil {
			return err
		}
		if d.RequiereAjusteInicial == nil {
			return eventos.Permanente(fmt.Errorf("%s sin requiereAjusteInicial", e.Type))
		}
		return guardarModulo(ctx, tx, e, d.Modulos, *d.RequiereAjusteInicial, false)
	case TipoOrganizacionSnapshot:
		var d struct {
			Establecimientos *[]establecimiento `json:"establecimientos"`
			Usuarios         *[]usuario         `json:"usuarios"`
			Modulos          *modulos           `json:"modulos"`
		}
		if err := decodificar(e, &d); err != nil {
			return err
		}
		if d.Establecimientos == nil || d.Usuarios == nil {
			return eventos.Permanente(fmt.Errorf("%s sin establecimientos o sin usuarios", e.Type))
		}
		if err := guardarEstablecimientos(ctx, tx, e, *d.Establecimientos); err != nil {
			return err
		}
		if err := guardarUsuarios(ctx, tx, e, *d.Usuarios); err != nil {
			return err
		}
		return guardarModulo(ctx, tx, e, d.Modulos, false, true)
	}
	return eventos.Permanente(fmt.Errorf("tipo inesperado %s", e.Type))
}

func decodificar(e eventos.Event, d any) error {
	if err := e.Decode(d); err != nil {
		return eventos.Permanente(fmt.Errorf("data de %s: %w", e.Type, err))
	}
	return nil
}

func guardarProductos(ctx context.Context, tx pgx.Tx, e eventos.Event, ps []producto) error {
	for _, p := range ps {
		if err := p.validar(); err != nil {
			return eventos.Permanente(fmt.Errorf("%s: %w", e.Type, err))
		}
	}
	b, err := json.Marshal(ps)
	if err != nil {
		return err
	}
	q := sqlc.New(tx)
	cambiados, err := q.GuardarProductos(ctx, sqlc.GuardarProductosParams{TenantID: e.TenantID, Productos: b})
	if err != nil || len(cambiados) == 0 {
		return err
	}
	if err := q.BorrarUnidades(ctx, cambiados); err != nil {
		return err
	}
	return q.InsertarUnidades(ctx, sqlc.InsertarUnidadesParams{TenantID: e.TenantID, Productos: b, Cambiados: cambiados})
}

func guardarEstablecimientos(ctx context.Context, tx pgx.Tx, e eventos.Event, es []establecimiento) error {
	for _, est := range es {
		if err := est.validar(); err != nil {
			return eventos.Permanente(fmt.Errorf("%s: %w", e.Type, err))
		}
	}
	b, err := json.Marshal(es)
	if err != nil {
		return err
	}
	return sqlc.New(tx).GuardarEstablecimientos(ctx, sqlc.GuardarEstablecimientosParams{TenantID: e.TenantID, Establecimientos: b})
}

// guardarUsuarios reemplaza completas las asignaciones de los que cambiaron.
func guardarUsuarios(ctx context.Context, tx pgx.Tx, e eventos.Event, us []usuario) error {
	for _, u := range us {
		if err := u.validar(); err != nil {
			return eventos.Permanente(fmt.Errorf("%s: %w", e.Type, err))
		}
	}
	b, err := json.Marshal(us)
	if err != nil {
		return err
	}
	q := sqlc.New(tx)
	cambiados, err := q.GuardarUsuarios(ctx, sqlc.GuardarUsuariosParams{TenantID: e.TenantID, Usuarios: b})
	if err != nil || len(cambiados) == 0 {
		return err
	}
	if err := q.BorrarUsuarioEstablecimientos(ctx, cambiados); err != nil {
		return err
	}
	return q.InsertarUsuarioEstablecimientos(ctx, sqlc.InsertarUsuarioEstablecimientosParams{TenantID: e.TenantID, Usuarios: b, Cambiados: cambiados})
}

func guardarModulo(ctx context.Context, tx pgx.Tx, e eventos.Event, m *modulos, requiereAjuste, snapshot bool) error {
	if m == nil || m.Inventario == nil || m.Facturacion == nil || m.Version < 1 {
		return eventos.Permanente(fmt.Errorf("%s sin modulos.inventario, modulos.facturacionElectronica o modulos.version", e.Type))
	}
	q := sqlc.New(tx)
	antes, err := q.EstadoInventarioParaActualizar(ctx) // espera a quien esté contando o cerrando
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	n, err := q.GuardarModulo(ctx, sqlc.GuardarModuloParams{
		TenantID: e.TenantID, ModuloOn: *m.Inventario, ModuloVersion: m.Version, RequiereAjuste: requiereAjuste, EsSnapshot: snapshot,
	})
	if err != nil {
		return err
	}
	if n > 0 {
		if err := cambioEstado(ctx, tx, e.TenantID, antes.Version, requiereAjuste); err != nil {
			return err
		}
	}
	return q.GuardarFacturacion(ctx, sqlc.GuardarFacturacionParams{FacturacionOn: pgtype.Bool{Bool: *m.Facturacion, Valid: true}, ModuloVersion: m.Version})
}

// cambioEstado, con el módulo ya guardado: si el estado cambió lo publica, y
// cada reactivación empieza el conteo de cero (H-INV-09).
func cambioEstado(ctx context.Context, tx pgx.Tx, tenant uuid.UUID, version int32, requiereAjuste bool) error {
	q := sqlc.New(tx)
	ahora, err := q.EstadoInventarioParaActualizar(ctx)
	if err != nil {
		return err
	}
	cambio, estado := ahora.Version != version, aplicacion.EstadoInventario(ahora.Estado)
	if estado == aplicacion.Inicializando && (cambio || requiereAjuste) {
		if err := q.BorrarConteoInicial(ctx); err != nil {
			return err
		}
	}
	if !cambio {
		return nil
	}
	return pg.EnTxDeEvento(ctx, tx, tenant, func(tx aplicacion.Tx) error {
		return tx.Publicar(ctx, aplicacion.EventoEstado(tenant, estado, int(ahora.Version)))
	})
}

// ConsumirCatalogo mantiene las réplicas de Catálogo hasta que ctx termine.
// pool es el del rol inventario_app; js, el de la conexión de consumidores (R86).
func ConsumirCatalogo(ctx context.Context, js jetstream.JetStream, pool *pgxpool.Pool) error {
	return consumir(ctx, js, pool, StreamCatalogo, DurableCatalogo, Catalogo,
		TipoProductoRegistrado, TipoProductoActualizado, TipoProductoBaja, TipoCatalogoSnapshot)
}

// ConsumirOrganizacion: como ConsumirCatalogo, con las de Organización.
func ConsumirOrganizacion(ctx context.Context, js jetstream.JetStream, pool *pgxpool.Pool) error {
	return consumir(ctx, js, pool, StreamOrganizacion, DurableOrganizacion, Organizacion,
		TipoEstablecimiento, TipoUsuarioRegistrado, TipoUsuarioActualizado, TipoUsuarioDesactivado, TipoModulos, TipoOrganizacionSnapshot)
}

func consumir(ctx context.Context, js jetstream.JetStream, pool *pgxpool.Pool, stream, durable string,
	fn func(context.Context, pgx.Tx, eventos.Event) error, tipos ...string) error {
	subjects := make([]string, 0, len(tipos))
	for _, tipo := range tipos {
		s, err := eventos.SubjectNATS(tipo)
		if err != nil {
			return err
		}
		subjects = append(subjects, s)
	}
	return eventos.Consume(ctx, js, eventos.ConsumerSpec{Pool: pool, Stream: stream, Durable: durable, Subjects: subjects}, fn)
}
