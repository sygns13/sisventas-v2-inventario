package httpapi

import (
	"net/http"

	"github.com/sygns13/sisventas-v2-libs-go/problem"

	"github.com/sygns13/sisventas-v2-inventario/internal/aplicacion"
)

// cierreJSON = CierreConteoDatos del contrato.
type cierreJSON struct {
	AceptarAvisos bool `json:"aceptarAvisos"`
}

// POST /conteo-inicial/{id}/cerrar; el cuerpo es opcional.
func (h handlers) cerrarConteoInicial(w http.ResponseWriter, r *http.Request) {
	id, err := idRecurso(r)
	var j cierreJSON
	if err == nil && r.ContentLength != 0 {
		err = leerJSON(w, r, &j)
	}
	var res aplicacion.EstadoConteo
	if err == nil {
		res, err = h.inv.CerrarConteoInicial(r.Context(), actor(r), id, j.AceptarAvisos)
	}
	if err != nil {
		escribirError(w, r, err)
		return
	}
	escribirJSON(w, r, http.StatusOK, res)
}

// problemaAvisos = ProblemaAvisosConteo del contrato (409).
func problemaAvisos(e *aplicacion.ErrAvisos) *problem.Problem {
	p := problem.Conflict("Hay productos por contar: cuéntelos o acepte los avisos (aceptarAvisos) para cerrar igual.")
	p.Title = "Conteo por revisar"
	return p.With("avisos", e.Avisos).With("totalAvisos", e.Total)
}
