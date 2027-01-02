package httpapi

import (
	"fmt"
	"net/http"

	"github.com/google/uuid"

	"github.com/sygns13/sisventas-v2-inventario/internal/aplicacion"
	"github.com/sygns13/sisventas-v2-inventario/internal/dominio"
)

// ordenJSON = OrdenLotesDatos.
type ordenJSON struct {
	ProductoID        *string   `json:"productoId"`
	EstablecimientoID *string   `json:"establecimientoId"`
	LoteIDs           *[]string `json:"loteIds"`
}

// PUT /lotes/{id}, con If-Match.
func (h handlers) modificarLote(w http.ResponseWriter, r *http.Request) {
	id, err := idRecurso(r)
	if err != nil {
		escribirError(w, r, err)
		return
	}
	version, err := leerIfMatch(r)
	if err != nil {
		escribirError(w, r, err)
		return
	}
	var j loteJSON
	if err := leerJSON(w, r, &j); err != nil {
		escribirError(w, r, err)
		return
	}
	errs := dominio.Errores{}
	d := j.datos(errs, "")
	if err := errs.Err(); err != nil {
		escribirError(w, r, err)
		return
	}
	l, err := h.inv.ModificarLote(r.Context(), actor(r), id, version, d)
	if err != nil {
		escribirError(w, r, err)
		return
	}
	ponerETag(w, l.Version)
	escribirJSON(w, r, http.StatusOK, aplicacion.VistaLote(l))
}

// PUT /lotes/orden.
func (h handlers) ordenarLotes(w http.ResponseWriter, r *http.Request) {
	var j ordenJSON
	if err := leerJSON(w, r, &j); err != nil {
		escribirError(w, r, err)
		return
	}
	errs := dominio.Errores{}
	producto := uuidObligatorio(errs, "productoId", j.ProductoID)
	establecimiento := uuidObligatorio(errs, "establecimientoId", j.EstablecimientoID)
	var ids []uuid.UUID
	for i, s := range obligatorio(errs, "loteIds", j.LoteIDs) {
		ids = append(ids, uuidObligatorio(errs, fmt.Sprintf("loteIds[%d]", i), &s))
	}
	err := errs.Err()
	if err == nil {
		err = h.inv.OrdenarLotes(r.Context(), actor(r), establecimiento, producto, ids)
	}
	if err != nil {
		escribirError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// POST /lotes/{id}/desactivar → 204 (idempotente).
func (h handlers) desactivarLote(w http.ResponseWriter, r *http.Request) {
	id, err := idRecurso(r)
	if err == nil {
		err = h.inv.DesactivarLote(r.Context(), actor(r), id)
	}
	if err != nil {
		escribirError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
