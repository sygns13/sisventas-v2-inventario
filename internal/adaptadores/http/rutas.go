// Package httpapi expone los comandos REST del servicio
// (contratos/openapi/inventario.v1.yaml) con errores RFC 9457.
// Las lecturas van por el subgrafo GraphQL, en POST /graphql con la misma
// autenticación (Opciones.GraphQL).
package httpapi

import (
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/sygns13/sisventas-v2-libs-go/auth"
	"github.com/sygns13/sisventas-v2-libs-go/problem"

	"github.com/sygns13/sisventas-v2-inventario/internal/permisos"
)

// Prefijo de las rutas detrás de Traefik (PathPrefix /api/inventario).
const Prefijo = "/api/inventario"

// Opciones de las rutas (todas obligatorias).
type Opciones struct {
	// Autenticacion: auth.HTTPMiddleware(verificador). Valida el JWT aunque la
	// petición no venga por Traefik (ADR-019) y deja el tenant del token en el
	// contexto. La política va en el verificador (permisos.Politica()).
	Autenticacion func(http.Handler) http.Handler
	// Idempotencia: middleware Idempotency-Key (idem.Middleware) para las altas.
	Idempotencia func(http.Handler) http.Handler
	// Inventario: casos de uso (aplicacion.NuevoServicio).
	Inventario Inventario
	// GraphQL: subgrafo de lectura (graphqlapi.Handler), en POST RutaGraphQL.
	// Está fuera de Prefijo: Traefik no lo expone, solo lo llama el router.
	GraphQL http.Handler
}

// RutaGraphQL: routing_url del subgrafo en el supergrafo
// (http://inventario:8080/graphql).
const RutaGraphQL = "/graphql"

// Rutas registra las rutas del servicio en r (httpx.NewServer). Todo lo que
// cuelga de Prefijo exige JWT válido y empresa activa, incluso las rutas
// inexistentes (404) y los métodos no admitidos (405).
func Rutas(opt Opciones) func(r chi.Router) {
	switch {
	case opt.Autenticacion == nil:
		panic("httpapi: falta Opciones.Autenticacion (auth.HTTPMiddleware)")
	case opt.Idempotencia == nil:
		panic("httpapi: falta Opciones.Idempotencia (idem.Middleware)")
	case opt.Inventario == nil:
		panic("httpapi: falta Opciones.Inventario (aplicacion.NuevoServicio)")
	case opt.GraphQL == nil:
		panic("httpapi: falta Opciones.GraphQL (graphqlapi.Handler)")
	}
	h := handlers{inv: opt.Inventario}
	return func(r chi.Router) {
		r.With(opt.Autenticacion, RequiereEmpresa).Post(RutaGraphQL, opt.GraphQL.ServeHTTP)
		r.Route(Prefijo, func(r chi.Router) {
			r.Use(opt.Autenticacion, RequiereEmpresa)
			r.MethodNotAllowed(func(w http.ResponseWriter, r *http.Request) {
				problem.Write(w, r, problem.New(http.StatusMethodNotAllowed, "Método no admitido en este recurso."))
			})
			r.NotFound(func(w http.ResponseWriter, r *http.Request) {
				problem.Write(w, r, problem.NotFound("Recurso no encontrado."))
			})
			r.Group(func(r chi.Router) {
				r.Use(auth.Require(permisos.Movimientos))
				r.With(opt.Idempotencia).Post("/movimientos", h.registrarMovimiento)
				r.With(opt.Idempotencia).Post("/ajustes", h.registrarAjuste)
				r.With(opt.Idempotencia).Post("/transferencias", h.registrarTransferencia)
				r.Put("/lotes/orden", h.ordenarLotes)
				r.Put("/lotes/{id}", h.modificarLote)
				r.Post("/lotes/{id}/desactivar", h.desactivarLote)
				r.Post("/conteo-inicial/{id}/cerrar", h.cerrarConteoInicial)
			})
		})
	}
}
