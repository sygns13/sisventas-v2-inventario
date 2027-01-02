package httpapi

import (
	"context"
	"fmt"
	"net/http"
	"time"

	"github.com/google/uuid"

	"github.com/sygns13/sisventas-v2-libs-go/auth"

	"github.com/sygns13/sisventas-v2-inventario/internal/aplicacion"
	"github.com/sygns13/sisventas-v2-inventario/internal/dominio"
)

// Inventario son los casos de uso que exponen estas rutas (*aplicacion.Servicio).
type Inventario interface {
	RegistrarMovimiento(ctx context.Context, actor string, d aplicacion.DatosMovimiento) (dominio.Documento, error)
	RegistrarAjuste(ctx context.Context, actor string, d aplicacion.DatosAjuste) (dominio.Documento, error)
	RegistrarTransferencia(ctx context.Context, actor string, d aplicacion.DatosTransferencia) (dominio.Documento, error)
	ModificarLote(ctx context.Context, actor string, id uuid.UUID, version int, d dominio.DatosLote) (dominio.Lote, error)
	OrdenarLotes(ctx context.Context, actor string, establecimiento, producto uuid.UUID, ids []uuid.UUID) error
	DesactivarLote(ctx context.Context, actor string, id uuid.UUID) error
	CerrarConteoInicial(ctx context.Context, actor string, establecimiento uuid.UUID, aceptarAvisos bool) (aplicacion.EstadoConteo, error)
}

type handlers struct {
	inv Inventario
}

// actor: sub del token. Las rutas van después de auth.HTTPMiddleware, así que
// el principal siempre está.
func actor(r *http.Request) string {
	p, _ := auth.FromContext(r.Context())
	return p.Sub
}

// movimientoJSON = MovimientoDatos del contrato. Punteros: distinguir "falta"
// de "vacío".
type movimientoJSON struct {
	Tipo              *string      `json:"tipo"`
	EstablecimientoID *string      `json:"establecimientoId"`
	MotivoCodigo      *string      `json:"motivoCodigo"`
	Motivo            *string      `json:"motivo"`
	Lineas            *[]lineaJSON `json:"lineas"`
}

type lineaJSON struct {
	ProductoID       *string   `json:"productoId"`
	ProductoUnidadID *string   `json:"productoUnidadId"`
	Cantidad         *string   `json:"cantidad"`
	LoteID           *string   `json:"loteId"`
	LoteNuevo        *loteJSON `json:"loteNuevo"`
	CostoUnitario    *string   `json:"costoUnitario"`
}

// loteJSON = LoteDatos.
type loteJSON struct {
	Codigo           *string `json:"codigo"`
	FechaVencimiento *string `json:"fechaVencimiento"`
}

func (j loteJSON) datos(errs dominio.Errores, prefijo string) dominio.DatosLote {
	return dominio.DatosLote{Codigo: obligatorio(errs, prefijo+"codigo", j.Codigo), FechaVencimiento: j.FechaVencimiento}
}

// ajusteJSON = AjusteDatos.
type ajusteJSON struct {
	EstablecimientoID *string       `json:"establecimientoId"`
	Inicial           bool          `json:"inicial"`
	MotivoCodigo      *string       `json:"motivoCodigo"`
	Motivo            *string       `json:"motivo"`
	Lineas            *[]conteoJSON `json:"lineas"`
}

type conteoJSON struct {
	ProductoID       *string `json:"productoId"`
	ProductoUnidadID *string `json:"productoUnidadId"`
	LoteID           *string `json:"loteId"`
	CantidadContada  *string `json:"cantidadContada"`
}

func campo(i int, nombre string) string { return fmt.Sprintf("lineas[%d].%s", i, nombre) }

// POST /movimientos, con Idempotency-Key.
func (h handlers) registrarMovimiento(w http.ResponseWriter, r *http.Request) {
	var j movimientoJSON
	if err := leerJSON(w, r, &j); err != nil {
		escribirError(w, r, err)
		return
	}
	errs := dominio.Errores{}
	d := aplicacion.DatosMovimiento{
		Tipo: dominio.TipoDocumento(obligatorio(errs, "tipo", j.Tipo)), EstablecimientoID: uuidObligatorio(errs, "establecimientoId", j.EstablecimientoID),
		MotivoCodigo: obligatorio(errs, "motivoCodigo", j.MotivoCodigo), Motivo: j.Motivo,
	}
	for i, l := range obligatorio(errs, "lineas", j.Lineas) {
		m := aplicacion.LineaMovimiento{
			ProductoID: uuidObligatorio(errs, campo(i, "productoId"), l.ProductoID), ProductoUnidadID: uuidObligatorio(errs, campo(i, "productoUnidadId"), l.ProductoUnidadID),
			Cantidad: obligatorio(errs, campo(i, "cantidad"), l.Cantidad), LoteID: leerUUID(errs, campo(i, "loteId"), l.LoteID), CostoUnitario: l.CostoUnitario,
		}
		if l.LoteNuevo != nil {
			m.LoteNuevo = new(l.LoteNuevo.datos(errs, campo(i, "loteNuevo.")))
		}
		d.Lineas = append(d.Lineas, m)
	}
	if err := errs.Err(); err != nil {
		escribirError(w, r, err)
		return
	}
	responderDocumento(w, r)(h.inv.RegistrarMovimiento(r.Context(), actor(r), d))
}

// POST /ajustes, con Idempotency-Key.
func (h handlers) registrarAjuste(w http.ResponseWriter, r *http.Request) {
	var j ajusteJSON
	if err := leerJSON(w, r, &j); err != nil {
		escribirError(w, r, err)
		return
	}
	errs := dominio.Errores{}
	d := aplicacion.DatosAjuste{
		EstablecimientoID: uuidObligatorio(errs, "establecimientoId", j.EstablecimientoID), Inicial: j.Inicial,
		MotivoCodigo: obligatorio(errs, "motivoCodigo", j.MotivoCodigo), Motivo: j.Motivo,
	}
	for i, l := range obligatorio(errs, "lineas", j.Lineas) {
		d.Lineas = append(d.Lineas, aplicacion.LineaConteo{
			ProductoID: uuidObligatorio(errs, campo(i, "productoId"), l.ProductoID), ProductoUnidadID: leerUUID(errs, campo(i, "productoUnidadId"), l.ProductoUnidadID),
			LoteID: leerUUID(errs, campo(i, "loteId"), l.LoteID), CantidadContada: obligatorio(errs, campo(i, "cantidadContada"), l.CantidadContada),
		})
	}
	if err := errs.Err(); err != nil {
		escribirError(w, r, err)
		return
	}
	responderDocumento(w, r)(h.inv.RegistrarAjuste(r.Context(), actor(r), d))
}

// documentoJSON = DocumentoMovimiento del contrato REST.
type documentoJSON struct {
	ID                       uuid.UUID        `json:"id"`
	Tipo                     string           `json:"tipo"`
	EstablecimientoID        uuid.UUID        `json:"establecimientoId"`
	EstablecimientoDestinoID *uuid.UUID       `json:"establecimientoDestinoId"`
	MotivoCodigo             *string          `json:"motivoCodigo"`
	Motivo                   *string          `json:"motivo"`
	EsConteoInicial          bool             `json:"esConteoInicial"`
	Guia                     *guiaResp        `json:"guia"`
	CreadoEn                 time.Time        `json:"creadoEn"`
	Movimientos              []movimientoResp `json:"movimientos"`
}

type movimientoResp struct {
	ID                uuid.UUID  `json:"id"`
	Tipo              string     `json:"tipo"`
	ProductoID        uuid.UUID  `json:"productoId"`
	EstablecimientoID uuid.UUID  `json:"establecimientoId"`
	LoteID            *uuid.UUID `json:"loteId"`
	CantidadBase      string     `json:"cantidadBase"`
	SaldoBase         string     `json:"saldoBase"`
	CostoUnitario     *string    `json:"costoUnitario"`
	FechaNegocio      string     `json:"fechaNegocio"`
}

func responderDocumento(w http.ResponseWriter, r *http.Request) func(dominio.Documento, error) {
	return func(d dominio.Documento, err error) {
		if err != nil {
			escribirError(w, r, err)
			return
		}
		v := aplicacion.VistaDocumento(d)
		res := documentoJSON{
			ID: v.ID, Tipo: v.Tipo, EstablecimientoID: v.EstablecimientoID,
			EstablecimientoDestinoID: v.EstablecimientoDestinoID, MotivoCodigo: v.MotivoCodigo, Motivo: v.Motivo, Guia: vistaGuia(d.Guia),
			EsConteoInicial: v.EsConteoInicial, CreadoEn: v.CreadoEn, Movimientos: make([]movimientoResp, 0, len(v.Movimientos)),
		}
		for _, m := range v.Movimientos {
			res.Movimientos = append(res.Movimientos, movimientoResp{
				ID: m.ID, Tipo: m.Tipo, ProductoID: m.ProductoID, EstablecimientoID: m.EstablecimientoID, LoteID: m.LoteID,
				CantidadBase: m.CantidadBase, SaldoBase: m.SaldoBase, CostoUnitario: m.CostoUnitario, FechaNegocio: m.FechaNegocio,
			})
		}
		escribirJSON(w, r, http.StatusCreated, res)
	}
}
