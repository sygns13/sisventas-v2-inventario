// Package graphqlapi expone el subgrafo de lectura de Inventario (design §4.3,
// ADR-008; Federation v2.5 con gqlgen). Lo compone el router Cosmo
// (13-graphql-lectura); el servicio lo sirve en POST /graphql
// (httpapi.RutaGraphQL, sin ruta de Traefik: solo lo llama el router), detrás de
// auth.HTTPMiddleware y httpapi.RequiereEmpresa. El router no decide permisos:
// cada consulta y cada entidad verifica inventario:leer, y el tenant sale
// siempre del token.
//
// Errores (R165): mensaje enmascarado y extensions.code estable
// (UNAUTHENTICATED, FORBIDDEN, BAD_USER_INPUT, INTERNAL); los de validación de
// la consulta conservan los de gqlgen.
package graphqlapi

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"sort"
	"strings"

	"github.com/99designs/gqlgen/graphql"
	"github.com/99designs/gqlgen/graphql/handler"
	"github.com/99designs/gqlgen/graphql/handler/extension"
	"github.com/99designs/gqlgen/graphql/handler/lru"
	"github.com/99designs/gqlgen/graphql/handler/transport"
	"github.com/vektah/gqlparser/v2/ast"
	"github.com/vektah/gqlparser/v2/gqlerror"

	"github.com/sygns13/sisventas-v2-libs-go/auth"
	"github.com/sygns13/sisventas-v2-libs-go/datos"

	"github.com/sygns13/sisventas-v2-inventario/internal/adaptadores/graphql/generado"
	"github.com/sygns13/sisventas-v2-inventario/internal/adaptadores/graphql/modelo"
	"github.com/sygns13/sisventas-v2-inventario/internal/aplicacion"
	"github.com/sygns13/sisventas-v2-inventario/internal/dominio"
	"github.com/sygns13/sisventas-v2-inventario/internal/permisos"
)

// Códigos de extensions.code.
const (
	CodigoNoAutenticado = "UNAUTHENTICATED"
	CodigoProhibido     = "FORBIDDEN"
	CodigoEntrada       = "BAD_USER_INPUT"
	CodigoInterno       = "INTERNAL"
)

// Handler del subgrafo sobre las consultas. Va detrás de la autenticación
// (httpapi.Opciones.GraphQL). Solo POST (el router no usa GET); con
// introspección (servicio interno, R228): los límites de
// profundidad y costo los pone el router.
func Handler(c *aplicacion.Consultas) http.Handler {
	srv := handler.New(generado.NewExecutableSchema(generado.Config{Resolvers: &Resolver{c: c}}))
	srv.AddTransport(transport.POST{})
	srv.SetQueryCache(lru.New[*ast.QueryDocument](1000))
	srv.Use(extension.Introspection{})
	srv.SetErrorPresenter(presentar)
	srv.SetRecoverFunc(func(ctx context.Context, p any) error {
		slog.ErrorContext(ctx, "pánico en un resolver", slog.Any("panico", p))
		return fmt.Errorf("%w: %v", errPanico, p)
	})
	return conCargadores(c, srv)
}

var errPanico = errors.New("graphql: pánico")

// presentar enmascara los errores de los resolvers (R165). Los de la
// consulta (sintaxis, validación, argumentos) no tienen causa y vienen de
// gqlgen con su código: se dejan.
func presentar(ctx context.Context, err error) *gqlerror.Error {
	g := graphql.DefaultErrorPresenter(ctx, err)
	if g.Err == nil {
		if _, ok := g.Extensions["code"]; ok || g.Message != "" {
			return g
		}
	}
	codigo, mensaje := clasificar(g.Err)
	if codigo == CodigoInterno {
		slog.ErrorContext(ctx, "error en el subgrafo", slog.String("ruta", g.Path.String()), slog.Any("error", g.Err))
	}
	return &gqlerror.Error{
		Message: mensaje, Path: g.Path, Locations: g.Locations,
		Extensions: map[string]any{"code": codigo},
	}
}

func clasificar(err error) (codigo, mensaje string) {
	var val *dominio.ErrValidacion
	switch {
	case errors.Is(err, auth.ErrSinPrincipal):
		return CodigoNoAutenticado, "Falta el token (Authorization: Bearer)."
	case errors.Is(err, auth.ErrSinEmpresa), errors.Is(err, datos.ErrSinTenant):
		return CodigoProhibido, "Esta operación requiere una empresa activa."
	case errors.Is(err, auth.ErrPermiso):
		return CodigoProhibido, "No tiene permiso para esta operación."
	case errors.Is(err, dominio.ErrNoAsignado):
		return CodigoProhibido, aplicacion.MsgNoAsignado
	case errors.Is(err, dominio.ErrSinPerfil):
		return CodigoProhibido, aplicacion.MsgSinPerfil
	case errors.As(err, &val):
		return CodigoEntrada, mensajeValidacion(val)
	}
	return CodigoInterno, "Error interno."
}

// mensajeValidacion: "campo: mensaje; …" (el router solo deja pasar code
// en extensions; los campos van en el mensaje).
func mensajeValidacion(v *dominio.ErrValidacion) string {
	campos := make([]string, 0, len(v.Campos))
	for c := range v.Campos {
		campos = append(campos, c)
	}
	sort.Strings(campos)
	partes := make([]string, 0, len(campos))
	for _, c := range campos {
		partes = append(partes, c+": "+strings.Join(v.Campos[c], " "))
	}
	return strings.Join(partes, "; ")
}

// leer: inventario:leer, en cada consulta y en _entities (requirements §5.1).
func leer(ctx context.Context) error { return auth.Autorizar(ctx, permisos.Leer) }

// leerAsignados: inventario:leer y los establecimientos del usuario, para las
// consultas por establecimiento (H-INV-11).
func leerAsignados(ctx context.Context) (aplicacion.Asignacion, error) {
	if err := leer(ctx); err != nil {
		return aplicacion.Asignacion{}, err
	}
	return cargadoresDe(ctx).asignacion()
}

// usuario del token.
func usuario(ctx context.Context) aplicacion.Usuario {
	p, _ := auth.FromContext(ctx)
	return aplicacion.Usuario{ID: p.Sub, LeeTodos: p.Tiene(permisos.RolReportes)}
}

// costo: nil para quien no tiene inventario:costos (R647).
func costo(ctx context.Context, d *dominio.Decimal) *dominio.Decimal {
	if auth.Autorizar(ctx, permisos.Costos) != nil {
		return nil
	}
	return d
}

// valor de un argumento con valor por defecto: solo un null explícito llega nil.
func valor[T any](p *T, def T) T {
	if p == nil {
		return def
	}
	return *p
}

const tamanoPredeterminado = 50 // el del SDL

func pedidoPagina(pagina, tamano *int) aplicacion.PedidoPagina {
	return aplicacion.PedidoPagina{Pagina: valor(pagina, 0), Tamano: valor(tamano, tamanoPredeterminado)}
}

func envolver[T, M any](vs []T, fn func(T) M) []*M {
	out := make([]*M, 0, len(vs))
	for _, v := range vs {
		out = append(out, new(fn(v)))
	}
	return out
}

func existencias(es []dominio.Existencia) []*modelo.Existencias {
	return envolver(es, func(e dominio.Existencia) modelo.Existencias { return modelo.Existencias{Existencia: e} })
}

func lotes(ls []dominio.Lote) []*modelo.Lote {
	return envolver(ls, func(l dominio.Lote) modelo.Lote { return modelo.Lote{Lote: l} })
}

func movimientos(ms []aplicacion.MovimientoKardex) []*modelo.Movimiento {
	return envolver(ms, func(m aplicacion.MovimientoKardex) modelo.Movimiento { return modelo.Movimiento{MovimientoKardex: m} })
}

func claves(es []dominio.Existencia) []aplicacion.ClaveExistencia {
	out := make([]aplicacion.ClaveExistencia, 0, len(es))
	for _, e := range es {
		out = append(out, claveDe(e))
	}
	return out
}

func avance(a aplicacion.AvanceConteo) generado.ConteoEstablecimiento {
	return generado.ConteoEstablecimiento{
		Establecimiento: &modelo.Establecimiento{ID: a.EstablecimientoID}, Cerrado: a.CerradoEn != nil, CerradoEn: a.CerradoEn,
		Contados: a.Contados, PorContar: a.PorContar, TotalAvisos: a.TotalAvisos,
		Avisos: envolver(a.Avisos, func(v aplicacion.AvisoConteo) generado.AvisoConteo {
			return generado.AvisoConteo{Producto: &modelo.Producto{ID: v.ProductoID}, Motivo: v.Motivo}
		}),
	}
}
