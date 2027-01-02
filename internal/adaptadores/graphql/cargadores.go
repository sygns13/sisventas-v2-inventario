package graphqlapi

import (
	"context"
	"net/http"
	"sync"
	"time"

	"github.com/99designs/gqlgen/graphql"
	"github.com/google/uuid"
	"github.com/vektah/gqlparser/v2/ast"
	"github.com/vikstrous/dataloadgen"

	"github.com/sygns13/sisventas-v2-inventario/internal/adaptadores/graphql/modelo"
	"github.com/sygns13/sisventas-v2-inventario/internal/aplicacion"
	"github.com/sygns13/sisventas-v2-inventario/internal/dominio"
)

// esperaLote: cuánto junta claves cada DataLoader antes de consultar. Las
// listas y _entities no dependen de esta espera: su resolver precarga el lote
// completo (precargar…); la espera solo agrupa lo que gqlgen pide en paralelo
// fuera de ellas (R233).
const esperaLote = 3 * time.Millisecond

// cargador: DataLoader con su lectura por lotes, para poder precargarlo. Una
// clave que no existe en el tenant da el valor cero de V (nil).
type cargador[K comparable, V any] struct {
	dl   *dataloadgen.Loader[K, V]
	leer func(context.Context, []K) (map[K]V, error)
}

func nuevoCargador[K comparable, V any](leer func(context.Context, []K) (map[K]V, error)) cargador[K, V] {
	completo := func(ctx context.Context, ks []K) (map[K]V, error) {
		vs, err := leer(ctx, ks)
		if err != nil {
			return nil, err
		}
		out := make(map[K]V, len(ks))
		for _, k := range ks {
			out[k] = vs[k]
		}
		return out, nil
	}
	return cargador[K, V]{leer: completo, dl: dataloadgen.NewMappedLoader(completo, dataloadgen.WithWait(esperaLote))}
}

func (c cargador[K, V]) uno(ctx context.Context, k K) (V, error) { return c.dl.Load(ctx, k) }

// varios lee las claves en una sola consulta y las deja en el caché, también
// las que no existen.
func (c cargador[K, V]) varios(ctx context.Context, ks []K) (map[K]V, error) {
	unicas := make([]K, 0, len(ks))
	vistas := make(map[K]bool, len(ks))
	for _, k := range ks {
		if !vistas[k] {
			vistas[k] = true
			unicas = append(unicas, k)
		}
	}
	if len(unicas) == 0 {
		return nil, nil
	}
	vs, err := c.leer(ctx, unicas)
	for k, v := range vs {
		c.dl.Prime(k, v)
	}
	return vs, err
}

// porClave: a lo más uno por clave.
func porClave[K comparable, V any](vs []V, err error, clave func(V) K) (map[K]*V, error) {
	out := make(map[K]*V, len(vs))
	for i := range vs {
		out[clave(vs[i])] = &vs[i]
	}
	return out, err
}

// agrupar: los de cada clave, en su orden.
func agrupar[K comparable, V any](vs []V, err error, clave func(V) K) (map[K][]V, error) {
	out := map[K][]V{}
	for _, v := range vs {
		out[clave(v)] = append(out[clave(v)], v)
	}
	return out, err
}

func claveDe(e dominio.Existencia) aplicacion.ClaveExistencia {
	return aplicacion.ClaveExistencia{ProductoID: e.ProductoID, EstablecimientoID: e.EstablecimientoID}
}

// cargadores: DataLoader por petición. El caché dura lo que la petición; el
// tenant es el de su contexto (ADR-005).
type cargadores struct {
	// asignacion del usuario (H-INV-11): se lee una vez, la primera que hace falta.
	asignacion  func() (aplicacion.Asignacion, error)
	existencias cargador[aplicacion.ClaveExistencia, *dominio.Existencia]
	porProducto cargador[uuid.UUID, []dominio.Existencia]
	// lotes de cada existencia: todos y solo los vigentes.
	lotes, vigentes cargador[aplicacion.ClaveExistencia, []dominio.Lote]
	lotesPorID      cargador[uuid.UUID, *dominio.Lote]
	documentos      cargador[uuid.UUID, *dominio.Documento]
	movimientos     cargador[uuid.UUID, []aplicacion.MovimientoKardex] // por documento
}

func nuevosCargadores(ctx context.Context, c *aplicacion.Consultas) *cargadores {
	asignacion := sync.OnceValues(func() (aplicacion.Asignacion, error) { return c.Asignacion(ctx, usuario(ctx)) })
	l := c.Lecturas()
	lotes := func(vigentes bool) cargador[aplicacion.ClaveExistencia, []dominio.Lote] {
		return nuevoCargador(func(ctx context.Context, ks []aplicacion.ClaveExistencia) (map[aplicacion.ClaveExistencia][]dominio.Lote, error) {
			ls, err := l.LotesDeExistencias(ctx, ks, vigentes, c.Hoy())
			return agrupar(ls, err, func(l dominio.Lote) aplicacion.ClaveExistencia {
				return aplicacion.ClaveExistencia{ProductoID: l.ProductoID, EstablecimientoID: l.EstablecimientoID}
			})
		})
	}
	return &cargadores{
		asignacion: asignacion,
		existencias: nuevoCargador(func(ctx context.Context, ks []aplicacion.ClaveExistencia) (map[aplicacion.ClaveExistencia]*dominio.Existencia, error) {
			es, err := l.Existencias(ctx, ks)
			return porClave(es, err, claveDe)
		}),
		porProducto: nuevoCargador(func(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID][]dominio.Existencia, error) {
			de, err := asignacion()
			if err != nil {
				return nil, err
			}
			es, err := l.ExistenciasDeProductos(ctx, ids, de)
			return agrupar(es, err, func(e dominio.Existencia) uuid.UUID { return e.ProductoID })
		}),
		lotes: lotes(false), vigentes: lotes(true),
		lotesPorID: nuevoCargador(func(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]*dominio.Lote, error) {
			ls, err := l.LotesPorID(ctx, ids)
			return porClave(ls, err, func(l dominio.Lote) uuid.UUID { return l.ID })
		}),
		documentos: nuevoCargador(func(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]*dominio.Documento, error) {
			ds, err := l.DocumentosPorID(ctx, ids)
			return porClave(ds, err, func(d dominio.Documento) uuid.UUID { return d.ID })
		}),
		movimientos: nuevoCargador(func(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID][]aplicacion.MovimientoKardex, error) {
			ms, err := l.MovimientosDeDocumentos(ctx, ids)
			return agrupar(ms, err, func(m aplicacion.MovimientoKardex) uuid.UUID { return m.DocumentoID })
		}),
	}
}

type claveCargadores struct{}

// conCargadores pone DataLoader nuevos en el contexto de cada petición.
func conCargadores(c *aplicacion.Consultas, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), claveCargadores{}, nuevosCargadores(r.Context(), c))))
	})
}

func cargadoresDe(ctx context.Context) *cargadores {
	c, _ := ctx.Value(claveCargadores{}).(*cargadores)
	return c
}

// paso de una ruta de la consulta: un campo y el tipo del objeto que lo
// contiene (para los fragmentos "... on Tipo").
type paso struct{ tipo, campo string }

func mas(ruta []paso, p ...paso) []paso { return append(ruta[:len(ruta):len(ruta)], p...) }

// pedidos: los campos de la selección actual que están en esa ruta (uno por
// alias). Vacío si la consulta no los pide.
func pedidos(ctx context.Context, ruta ...paso) []graphql.CollectedField {
	fc := graphql.GetFieldContext(ctx)
	if fc == nil || !graphql.HasOperationContext(ctx) {
		return nil
	}
	oc := graphql.GetOperationContext(ctx)
	sel := fc.Field.Selections
	var out []graphql.CollectedField
	for _, p := range ruta {
		var sig ast.SelectionSet
		out = nil
		for _, f := range graphql.CollectFields(oc, sel, []string{p.tipo}) {
			if f.Name == p.campo {
				sig, out = append(sig, f.Selections...), append(out, f)
			}
		}
		sel = sig
	}
	return out
}

func argumentos(ctx context.Context, f graphql.CollectedField) map[string]any {
	return f.ArgumentMap(graphql.GetOperationContext(ctx).Variables)
}

// Las precargas leen, en un lote por tipo, lo que la consulta pide de una lista
// que está en ruta dentro del campo actual. Si fallan, el resolver del campo
// vuelve a pedir la clave e informa el error.

func precargarProductos(ctx context.Context, ps []*modelo.Producto) {
	c := cargadoresDe(ctx)
	enEstablecimiento := paso{"Producto", "existencias"}
	var claves []aplicacion.ClaveExistencia
	for _, f := range pedidos(ctx, enEstablecimiento) {
		s, _ := argumentos(ctx, f)["establecimientoId"].(string)
		id, err := uuid.Parse(s)
		if err != nil {
			continue
		}
		if de, err := c.asignacion(); err != nil || !de.Permite(id) {
			continue
		}
		for _, p := range ps {
			if p != nil {
				claves = append(claves, aplicacion.ClaveExistencia{ProductoID: p.ID, EstablecimientoID: id})
			}
		}
	}
	vs, _ := c.existencias.varios(ctx, claves)
	es := make([]aplicacion.ClaveExistencia, 0, len(vs))
	for k, e := range vs {
		if e != nil {
			es = append(es, k)
		}
	}
	precargarLotes(ctx, es, enEstablecimiento)

	todas := paso{"Producto", "existenciasPorEstablecimiento"}
	if len(pedidos(ctx, todas)) == 0 {
		return
	}
	ids := make([]uuid.UUID, 0, len(ps))
	for _, p := range ps {
		if p != nil {
			ids = append(ids, p.ID)
		}
	}
	grupos, _ := c.porProducto.varios(ctx, ids)
	es = nil
	for _, g := range grupos {
		for _, e := range g {
			es = append(es, claveDe(e))
		}
	}
	precargarLotes(ctx, es, todas)
}

// precargarLotes de unas existencias.
func precargarLotes(ctx context.Context, es []aplicacion.ClaveExistencia, ruta ...paso) {
	c := cargadoresDe(ctx)
	hechos := map[bool]bool{}
	for _, f := range pedidos(ctx, mas(ruta, paso{"Existencias", "lotes"})...) {
		v, _ := argumentos(ctx, f)["vigentes"].(bool)
		if hechos[v] {
			continue
		}
		hechos[v] = true
		_, _ = c.lotesDe(v).varios(ctx, es)
	}
}

func (c *cargadores) lotesDe(vigentes bool) cargador[aplicacion.ClaveExistencia, []dominio.Lote] {
	if vigentes {
		return c.vigentes
	}
	return c.lotes
}

func precargarMovimientos(ctx context.Context, ms []*modelo.Movimiento, ruta ...paso) {
	c := cargadoresDe(ctx)
	if len(pedidos(ctx, mas(ruta, paso{"Movimiento", "lote"})...)) > 0 {
		var ids []uuid.UUID
		for _, m := range ms {
			if m.LoteID != nil {
				ids = append(ids, *m.LoteID)
			}
		}
		_, _ = c.lotesPorID.varios(ctx, ids)
	}
	if len(pedidos(ctx, mas(ruta, paso{"Movimiento", "documento"})...)) > 0 {
		ids := make([]uuid.UUID, 0, len(ms))
		for _, m := range ms {
			ids = append(ids, m.DocumentoID)
		}
		_, _ = c.documentos.varios(ctx, ids)
	}
}

// precargarDocumentos: tipo es DocumentoMovimiento o Transferencia.
func precargarDocumentos(ctx context.Context, ds []dominio.Documento, tipo string, ruta ...paso) {
	c := cargadoresDe(ctx)
	ids := make([]uuid.UUID, 0, len(ds))
	for i := range ds {
		c.documentos.dl.Prime(ds[i].ID, &ds[i])
		ids = append(ids, ds[i].ID)
	}
	ruta = mas(ruta, paso{tipo, "movimientos"})
	if len(pedidos(ctx, ruta...)) == 0 {
		return
	}
	grupos, _ := c.movimientos.varios(ctx, ids)
	var ms []*modelo.Movimiento
	for _, g := range grupos {
		ms = append(ms, movimientos(g)...)
	}
	precargarMovimientos(ctx, ms, ruta...)
}
