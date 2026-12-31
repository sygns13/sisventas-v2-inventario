package httpapi

import (
	"net/http"

	"github.com/sygns13/sisventas-v2-inventario/internal/aplicacion"
	"github.com/sygns13/sisventas-v2-inventario/internal/dominio"
)

// transferenciaJSON = TransferenciaDatos del contrato.
type transferenciaJSON struct {
	OrigenID  *string                   `json:"origenId"`
	DestinoID *string                   `json:"destinoId"`
	Motivo    *string                   `json:"motivo"`
	Lineas    *[]lineaTransferenciaJSON `json:"lineas"`
	Guia      *struct {
		Requerida     *bool                  `json:"requerida"`
		DatosTraslado *dominio.DatosTraslado `json:"datosTraslado"` // lo valida el dominio
	} `json:"guia"`
}

type lineaTransferenciaJSON struct {
	ProductoID       *string `json:"productoId"`
	ProductoUnidadID *string `json:"productoUnidadId"`
	Cantidad         *string `json:"cantidad"`
	LoteID           *string `json:"loteId"`
}

// POST /transferencias, con Idempotency-Key.
func (h handlers) registrarTransferencia(w http.ResponseWriter, r *http.Request) {
	var j transferenciaJSON
	if err := leerJSON(w, r, &j); err != nil {
		escribirError(w, r, err)
		return
	}
	errs := dominio.Errores{}
	d := aplicacion.DatosTransferencia{
		OrigenID: uuidObligatorio(errs, "origenId", j.OrigenID), DestinoID: uuidObligatorio(errs, "destinoId", j.DestinoID), Motivo: j.Motivo,
	}
	if j.Guia == nil {
		errs.Agregar("guia", msgObligatorio)
	} else {
		d.ConGuia, d.Traslado = obligatorio(errs, "guia.requerida", j.Guia.Requerida), j.Guia.DatosTraslado
	}
	for i, l := range obligatorio(errs, "lineas", j.Lineas) {
		d.Lineas = append(d.Lineas, aplicacion.LineaMovimiento{
			ProductoID: uuidObligatorio(errs, campo(i, "productoId"), l.ProductoID), ProductoUnidadID: uuidObligatorio(errs, campo(i, "productoUnidadId"), l.ProductoUnidadID),
			Cantidad: obligatorio(errs, campo(i, "cantidad"), l.Cantidad), LoteID: leerUUID(errs, campo(i, "loteId"), l.LoteID),
		})
	}
	if err := errs.Err(); err != nil {
		escribirError(w, r, err)
		return
	}
	responderDocumento(w, r)(h.inv.RegistrarTransferencia(r.Context(), actor(r), d))
}

// guiaResp: la guía de remisión en la respuesta.
type guiaResp struct {
	Estado string  `json:"estado"`
	Serie  *string `json:"serie"`
	Numero *string `json:"numero"`
}

// vistaGuia de una transferencia recién registrada: Facturación aún no la numera.
func vistaGuia(g *dominio.Guia) *guiaResp {
	if g == nil {
		return nil
	}
	return &guiaResp{Estado: string(g.Estado)}
}
