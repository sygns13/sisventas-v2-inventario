// Arnés HTTP → aplicación → PostgreSQL (RLS) de los comandos (07-inventario
// T3), con tokens del IdP falso de libs-go/auth/testkit. Al terminar cada
// prueba comprueba dos invariantes: todo evento del outbox cumple su JSON
// Schema, y el kardex cuadra con las existencias (INV-R3).
package integracion_test

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sygns13/sisventas-v2-libs-go/auth"
	authkit "github.com/sygns13/sisventas-v2-libs-go/auth/testkit"
	"github.com/sygns13/sisventas-v2-libs-go/eventos"
	"github.com/sygns13/sisventas-v2-libs-go/httpx"
	"github.com/sygns13/sisventas-v2-libs-go/idem"
	"github.com/sygns13/sisventas-v2-libs-go/testkit"

	graphqlapi "github.com/sygns13/sisventas-v2-inventario/internal/adaptadores/graphql"
	httpapi "github.com/sygns13/sisventas-v2-inventario/internal/adaptadores/http"
	natsapi "github.com/sygns13/sisventas-v2-inventario/internal/adaptadores/nats"
	"github.com/sygns13/sisventas-v2-inventario/internal/adaptadores/pg"
	"github.com/sygns13/sisventas-v2-inventario/internal/aplicacion"
	"github.com/sygns13/sisventas-v2-inventario/internal/contratos"
	"github.com/sygns13/sisventas-v2-inventario/internal/permisos"
)

type api struct {
	entorno
	idp     *authkit.IdP
	h       http.Handler
	relay   *pgxpool.Pool
	svc     *aplicacion.Servicio
	ventas  eventos.Handler
	compras eventos.Handler
	sqls    *consultasSQL // las del subgrafo
}

// nuevaAPI levanta una BD migrada con las réplicas de ambos tenants (ver
// sembrarReplicas) y el handler real.
func nuevaAPI(t *testing.T) *api {
	t.Helper()
	if testing.Short() {
		t.Skip("integración: requiere Docker")
	}
	t.Parallel()
	return montarAPI(t)
}

// montarAPI: como nuevaAPI, sin t.Parallel (las pruebas que miden o que
// llenan el pool corren solas).
func montarAPI(t *testing.T) *api {
	t.Helper()
	a := &api{entorno: nuevoEntorno(t), idp: authkit.NuevoIdP(t)}
	a.svc = aplicacion.NuevoServicio(pg.NuevoRepositorio(a.app), 2*time.Minute)
	a.ventas = natsapi.Ventas(a.svc)
	a.compras = natsapi.Compras(a.svc)
	a.relay = testkit.Pool(t, a.bd.Relay)
	cfg := a.idp.Config()
	cfg.Politica = permisos.Politica()
	v, err := auth.NewVerifier(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	a.sqls = &consultasSQL{}
	consultas, err := aplicacion.NuevasConsultas(pg.NuevoLector(a.sqls.pool(t, a.bd.App)), 30)
	if err != nil {
		t.Fatal(err)
	}
	a.h = httpx.Handler(httpx.Config{}, httpapi.Rutas(httpapi.Opciones{
		Autenticacion: auth.HTTPMiddleware(v),
		Idempotencia:  idem.Middleware(a.app, idem.Opciones{}),
		Inventario:    a.svc,
		GraphQL:       graphqlapi.Handler(consultas),
	}))
	val, err := contratos.NuevoValidador("../../contratos/eventos")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		evs := a.eventos(t)
		for _, e := range evs {
			if err := val.Validar(e.tipo, e.payload); err != nil {
				t.Errorf("evento %s no cumple su JSON Schema: %v\n%s", e.tipo, err, e.payload)
			}
		}
		t.Logf("contrato: %d eventos validados", len(evs))
	})
	for _, tid := range []uuid.UUID{testkit.TenantA, testkit.TenantB} {
		a.sembrarReplicas(t, tid)
	}
	return a
}

// ref: ids de las réplicas de un tenant. Productos: SIN (sin lotes, mínimo 5)
// y LOT (con lotes, sin mínimo), cada uno con UND (base) y CJ (×12); además
// FRA, sin lotes, con una unidad de factor 0.000001.
func ref(tid uuid.UUID, nombre string) string {
	return uuid.NewSHA1(tid, []byte("t3-"+nombre)).String()
}

func (a *api) sembrarReplicas(t *testing.T, tid uuid.UUID) {
	t.Helper()
	a.sql(t, tid, `INSERT INTO r_usuarios (tenant_id, usuario_id, todos_establecimientos, activo, version) VALUES ('{T}', $1, true, true, 1)`, subTodos)
	a.sql(t, tid, `INSERT INTO estado_tenant (tenant_id, modulo_on, estado, modulo_version) VALUES ('{T}', true, 'ACTIVO', 1)`)
	for _, e := range []struct {
		n      string
		activo bool
	}{{"EST", true}, {"EST2", true}, {"CERRADO", false}} {
		a.sql(t, tid, `INSERT INTO r_establecimientos (tenant_id, id, codigo, codigo_sunat, nombre, direccion, ubigeo, es_almacen, activo, version)
		               VALUES ('{T}', $1, $2, '0000', $2, 'Av. 1', '020101', true, $3, 1)`, ref(tid, e.n), e.n, e.activo)
	}
	for _, p := range []struct {
		n      string
		lotes  bool
		minimo *string
	}{{"SIN", false, new("5")}, {"LOT", true, nil}, {"FRA", false, nil}} {
		a.sql(t, tid, `INSERT INTO r_productos (tenant_id, id, codigo, nombre, controla_lotes, stock_minimo, categoria_id, activo, version)
		               VALUES ('{T}', $1, $2, $2, $3, $4::text::numeric, '{CAT}', true, 1)`, ref(tid, p.n), p.n, p.lotes, p.minimo)
		otra, factor := "CJ", "12"
		if p.n == "FRA" {
			otra, factor = "MIN", "0.000001"
		}
		a.sql(t, tid, `INSERT INTO r_producto_unidades (tenant_id, id, producto_id, nombre, abreviatura, codigo_sunat, factor, es_base, activo)
		               VALUES ('{T}', $1, $3, 'Unidad', 'UND', 'NIU', 1, true, true), ('{T}', $2, $3, 'Otra', $4, 'BX', $5::text::numeric, false, true)`,
			ref(tid, p.n+"/UND"), ref(tid, p.n+"/"+otra), ref(tid, p.n), otra, factor)
	}
}

func (a *api) sql(t *testing.T, tid uuid.UUID, s string, args ...any) {
	t.Helper()
	if _, err := a.exec(t.Context(), tid, s, args...); err != nil {
		t.Fatalf("%s: %v", s, err)
	}
}

// subTodos: el usuario de las pruebas, con todos los establecimientos en las
// dos empresas. Los de asignados_test.go tienen los suyos.
const subTodos = "sub-almacenero"

func (a *api) token(tid uuid.UUID) string { return a.tokenDe(tid, subTodos, "almacenero") }

func (a *api) tokenDe(tid uuid.UUID, sub string, roles ...string) string {
	return a.idp.Firmar(a.idp.Usuario(tid, roles...).Con("sub", sub))
}

type resp struct {
	*httptest.ResponseRecorder
	t *testing.T
}

// llamar sin t.Fatal: se puede usar desde otras goroutines.
func (a *api) llamar(t *testing.T, metodo, ruta, token string, cuerpo any, cab ...string) resp {
	b, err := json.Marshal(cuerpo)
	if err != nil {
		t.Error(err)
	}
	req := httptest.NewRequestWithContext(t.Context(), metodo, httpapi.Prefijo+ruta, strings.NewReader(string(b)))
	req.Header.Set("Authorization", "Bearer "+token)
	for i := 0; i+1 < len(cab); i += 2 {
		req.Header.Set(cab[i], cab[i+1])
	}
	rec := httptest.NewRecorder()
	a.h.ServeHTTP(rec, req)
	return resp{rec, t}
}

func (r resp) estado(want int) resp {
	r.t.Helper()
	if r.Code != want {
		r.t.Fatalf("estado %d, se esperaba %d: %s", r.Code, want, r.Body)
	}
	return r
}

func (r resp) json() obj {
	r.t.Helper()
	var m obj
	if err := json.Unmarshal(r.Body.Bytes(), &m); err != nil {
		r.t.Fatal(err)
	}
	return m
}

// errores exige 422 con error exactamente en esos campos; devuelve los mensajes.
func (r resp) errores(campos ...string) string {
	r.t.Helper()
	errs, _ := r.estado(http.StatusUnprocessableEntity).json()["errors"].(obj)
	slices.Sort(campos)
	if got := slices.Sorted(maps.Keys(errs)); !slices.Equal(got, campos) {
		r.t.Fatalf("errores en %v, se esperaban en %v: %s", got, campos, r.Body)
	}
	return fmt.Sprint(errs)
}

// movs resume los movimientos de un 201: "cantidad→saldo@costo".
func (r resp) movs() string {
	r.t.Helper()
	var out []string
	for _, m := range r.estado(http.StatusCreated).json()["movimientos"].([]any) {
		m := m.(obj)
		s := fmt.Sprintf("%s→%s", m["cantidadBase"], m["saldoBase"])
		if m["costoUnitario"] != nil {
			s += "@" + m["costoUnitario"].(string)
		}
		out = append(out, s)
	}
	return strings.Join(out, " ")
}

// linea arma una línea: producto/unidad ("SIN/CJ"), cantidad y pares extra.
func linea(tid uuid.UUID, unidad, cantidad string, extra ...any) obj {
	p, _, _ := strings.Cut(unidad, "/")
	l := obj{"productoId": ref(tid, p), "productoUnidadId": ref(tid, unidad), "cantidad": cantidad}
	for i := 0; i+1 < len(extra); i += 2 {
		l[extra[i].(string)] = extra[i+1]
	}
	return l
}

func conteo(tid uuid.UUID, producto, contada string, extra ...any) obj {
	l := obj{"productoId": ref(tid, producto), "cantidadContada": contada}
	for i := 0; i+1 < len(extra); i += 2 {
		l[extra[i].(string)] = extra[i+1]
	}
	return l
}

func (a *api) alta(t *testing.T, tid uuid.UUID, ruta string, cuerpo obj) resp {
	return a.llamar(t, http.MethodPost, ruta, a.token(tid), cuerpo, "Idempotency-Key", uuid.NewString())
}

func (a *api) mover(t *testing.T, tipo, motivo string, lineas ...obj) resp {
	tid := testkit.TenantA
	return a.alta(t, tid, "/movimientos", obj{"tipo": tipo, "establecimientoId": ref(tid, "EST"), "motivoCodigo": motivo, "lineas": lineas})
}

func (a *api) retirar(t *testing.T, lineas ...obj) resp {
	return a.mover(t, "RETIRO", "MERMA", lineas...)
}
func (a *api) ingresar(t *testing.T, lineas ...obj) resp {
	return a.mover(t, "INGRESO_LIBRE", "STOCK_INICIAL", lineas...)
}

func (a *api) contar(t *testing.T, lineas ...obj) resp {
	tid := testkit.TenantA
	return a.alta(t, tid, "/ajustes", obj{"establecimientoId": ref(tid, "EST"), "motivoCodigo": "CONTEO", "lineas": lineas})
}

// lote ingresa un lote nuevo de LOT y devuelve su id.
func (a *api) lote(t *testing.T, codigo, cantidad string, vence any) string {
	t.Helper()
	r := a.ingresar(t, linea(testkit.TenantA, "LOT/UND", cantidad, "loteNuevo", obj{"codigo": codigo, "fechaVencimiento": vence})).estado(http.StatusCreated)
	return r.json()["movimientos"].([]any)[0].(obj)["loteId"].(string)
}

// Vistas compactas de lo guardado del tenant A.
const (
	verExistencias = `SELECT concat_ws(' ', p.codigo, trim_scale(e.fisico)::text || '/' || trim_scale(e.reservado)::text, COALESCE('@' || trim_scale(e.costo_promedio)::text, '-'), 'v' || e.version)
	                    FROM existencias e JOIN r_productos p ON p.id = e.producto_id`
	verLotes = `SELECT concat_ws(' ', codigo, trim_scale(fisico)::text, COALESCE(fecha_vencimiento::text, '-'), 'o' || orden, CASE WHEN activo THEN 'activo' ELSE 'inactivo' END, 'v' || version) FROM lotes`
)

func (a *api) ver(t *testing.T, consulta string) string {
	t.Helper()
	return a.texto(t, testkit.TenantA, consulta)
}

type evento struct {
	tipo, agregado string
	version        int
	data           obj
	payload        []byte
}

// eventos devuelve el outbox en orden (rol relay).
func (a *api) eventos(t *testing.T) []evento {
	t.Helper()
	filas, err := a.relay.Query(context.WithoutCancel(t.Context()), `SELECT tipo, payload FROM outbox ORDER BY creado_en, id`)
	if err != nil {
		t.Fatal(err)
	}
	out, err := pgx.CollectRows(filas, func(f pgx.CollectableRow) (e evento, err error) {
		if err = f.Scan(&e.tipo, &e.payload); err != nil {
			return e, err
		}
		var sobre struct {
			Subject          string `json:"subject"`
			AggregateVersion int    `json:"aggregateversion"`
			Data             obj    `json:"data"`
		}
		err = json.Unmarshal(e.payload, &sobre)
		e.agregado, e.version, e.data = sobre.Subject, sobre.AggregateVersion, sobre.Data
		return e, err
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// nombres de los eventos desde la posición n, sin el prefijo ni la versión.
func (a *api) nombres(t *testing.T, n int) string {
	t.Helper()
	var out []string
	for _, e := range a.eventos(t)[n:] {
		out = append(out, strings.Split(e.tipo, ".")[3])
	}
	return strings.Join(out, " ")
}

// cuadrar: por cada existencia, la suma del kardex es el físico, el último
// saldo también, y con lotes el físico es la suma de sus lotes (INV-R3). Un
// FALTANTE_VENTA no mueve el físico (R608).
func (a *api) cuadrar(t *testing.T) {
	t.Helper()
	if s := a.ver(t, `SELECT e.producto_id || ': físico ' || e.fisico || ', kardex ' || COALESCE(k.suma, 0) || ', último saldo ' || COALESCE(k.ultimo, 0) || ', lotes ' || COALESCE(l.suma::text, '-')
		FROM existencias e
		LEFT JOIN LATERAL (SELECT sum(cantidad_base) AS suma, (array_agg(saldo_base ORDER BY registrado_en DESC, id DESC))[1] AS ultimo
		                     FROM movimientos m WHERE m.producto_id = e.producto_id AND m.establecimiento_id = e.establecimiento_id AND m.tipo <> 'FALTANTE_VENTA') k ON true
		LEFT JOIN LATERAL (SELECT sum(fisico) AS suma FROM lotes l WHERE l.producto_id = e.producto_id AND l.establecimiento_id = e.establecimiento_id) l ON true
		WHERE COALESCE(k.suma, 0) <> e.fisico OR COALESCE(k.ultimo, 0) <> e.fisico OR l.suma <> e.fisico`); s != "" {
		t.Errorf("el kardex no cuadra: %s", s)
	}
}

// cuadrarVentas: además, lo reservado de cada existencia y de cada lote es lo
// de las reservas vigentes.
func (a *api) cuadrarVentas(t *testing.T) {
	t.Helper()
	a.cuadrar(t)
	if s := a.ver(t, `SELECT e.producto_id || ': reservado ' || e.reservado || ', reservas ' || COALESCE(r.suma, 0) || ', lotes ' || COALESCE(l.suma::text, '-')
		FROM existencias e
		LEFT JOIN LATERAL (SELECT sum(x.cantidad_base) AS suma FROM reserva_lineas x JOIN reservas v ON v.id = x.reserva_id AND v.estado = 'VIGENTE'
		                    WHERE x.producto_id = e.producto_id AND x.establecimiento_id = e.establecimiento_id) r ON true
		LEFT JOIN LATERAL (SELECT sum(reservado) AS suma FROM lotes l WHERE l.producto_id = e.producto_id AND l.establecimiento_id = e.establecimiento_id) l ON true
		WHERE COALESCE(r.suma, 0) <> e.reservado OR l.suma <> e.reservado
		UNION ALL
		SELECT 'lote ' || l.codigo || ': reservado ' || l.reservado FROM lotes l
		 WHERE l.reservado <> COALESCE((SELECT sum(x.cantidad_base) FROM reserva_lineas x JOIN reservas v ON v.id = x.reserva_id AND v.estado = 'VIGENTE' WHERE x.lote_id = l.id), 0)`); s != "" {
		t.Errorf("lo reservado no cuadra: %s", s)
	}
}
