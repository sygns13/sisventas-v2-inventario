// Subgrafo de lectura (07-inventario T8; H-INV-08): POST /graphql → resolvers →
// DataLoader → PostgreSQL con RLS, contando las consultas SQL.
package integracion_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	httpapi "github.com/sygns13/sisventas-v2-inventario/internal/adaptadores/http"
	"github.com/sygns13/sisventas-v2-inventario/internal/dominio"
)

// consultasSQL registra las consultas de sqlc de un pool, por su nombre.
type consultasSQL struct {
	mu  sync.Mutex
	nom []string
	bd  *pgxpool.Pool
}

func (c *consultasSQL) TraceQueryStart(ctx context.Context, _ *pgx.Conn, d pgx.TraceQueryStartData) context.Context {
	if n, ok := strings.CutPrefix(d.SQL, "-- name: "); ok {
		n, _, _ = strings.Cut(n, " ")
		c.mu.Lock()
		c.nom = append(c.nom, n)
		c.mu.Unlock()
	}
	return ctx
}

func (*consultasSQL) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (c *consultasSQL) pool(t *testing.T, dsn string) *pgxpool.Pool {
	t.Helper()
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	cfg.ConnConfig.Tracer = c
	p, err := pgxpool.NewWithConfig(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(p.Close)
	c.bd = p
	return p
}

// tomar las registradas desde la última vez, ordenadas.
func (c *consultasSQL) tomar() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	slices.Sort(c.nom)
	s := strings.Join(c.nom, " ")
	c.nom = nil
	return s
}

type respuestaGQL struct {
	Data   obj `json:"data"`
	Errors []struct {
		Message    string `json:"message"`
		Extensions obj    `json:"extensions"`
	} `json:"errors"`
}

func (a *api) graphql(t *testing.T, token, consulta string, vars obj) (r respuestaGQL) {
	t.Helper()
	b, err := json.Marshal(obj{"query": consulta, "variables": vars})
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, httpapi.RutaGraphQL, strings.NewReader(string(b)))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()
	a.h.ServeHTTP(rec, req)
	if err := json.Unmarshal(rec.Body.Bytes(), &r); err != nil {
		t.Fatalf("%d %s: %v", rec.Code, rec.Body, err)
	}
	return r
}

// leer exige una respuesta sin errores y la devuelve como JSON, con los ids de
// prueba cambiados por sus nombres.
func (a *api) leer(t *testing.T, tid uuid.UUID, rol, consulta string, vars obj) string {
	t.Helper()
	r := a.graphql(t, a.tokenDe(tid, subTodos, rol), consulta, vars)
	if len(r.Errors) > 0 {
		t.Fatalf("errores: %+v", r.Errors)
	}
	return r.texto(t, tid)
}

func (r respuestaGQL) texto(t *testing.T, tid uuid.UUID) string {
	t.Helper()
	b, err := json.Marshal(r.Data)
	if err != nil {
		t.Fatal(err)
	}
	s := string(b)
	for _, n := range []string{"EST", "EST2", "CERRADO", "SIN", "LOT", "FRA", "SIN/CJ", "LOT/CJ"} {
		s = strings.ReplaceAll(s, ref(tid, n), n)
	}
	return strings.ReplaceAll(s, `"`, "")
}

// responde, en A: los datos como leer o, si hay errores, el primero como fallo.
func (a *api) responde(t *testing.T, token, consulta string, vars obj) string {
	t.Helper()
	r := a.graphql(t, token, consulta, vars)
	if len(r.Errors) > 0 {
		return fmt.Sprint(r.Errors[0].Extensions["code"], ": ", r.Errors[0].Message)
	}
	return r.texto(t, tA)
}

func (a *api) fallo(t *testing.T, token, consulta string, vars obj) string {
	t.Helper()
	r := a.graphql(t, token, consulta, vars)
	if len(r.Errors) == 0 {
		t.Fatalf("sin errores: %v", r.Data)
	}
	return fmt.Sprint(r.Errors[0].Extensions["code"], ": ", r.Errors[0].Message)
}

const qInventario = `query($e: ID!, $s: EstadoStock, $b: String, $c: ID, $p: Int = 0, $n: Int = 50) {
	inventario(establecimientoId: $e, estado: $s, buscar: $b, categoriaId: $c, pagina: $p, tamano: $n) {
		total items { producto { id } fisicoBase reservadoBase disponibleBase minimo estado costoPromedio } } }`

func TestGraphQL_Inventario(t *testing.T) {
	a := nuevaAPI(t)
	a.ingresar(t, linea(tA, "SIN/UND", "5", "costoUnitario", "2.5"), linea(tA, "FRA/UND", "3")).estado(201)
	a.sql(t, tA, `UPDATE r_productos SET nombre = 'Lápiz técnico 100%' WHERE id = $1`, ref(tA, "FRA"))
	a.sql(t, tA, `UPDATE existencias SET reservado = 1 WHERE producto_id = $1`, ref(tA, "SIN"))
	e := obj{"e": ref(tA, "EST")}
	const (
		fra = "{costoPromedio:null,disponibleBase:3,estado:OK,fisicoBase:3,minimo:null,producto:{id:FRA},reservadoBase:0}"
		lot = "{costoPromedio:null,disponibleBase:0,estado:AGOTADO,fisicoBase:0,minimo:null,producto:{id:LOT},reservadoBase:0}"
		sin = "{costoPromedio:2.5,disponibleBase:4,estado:BAJO,fisicoBase:5,minimo:5,producto:{id:SIN},reservadoBase:1}"
	)
	pagina := func(total int, items ...string) string {
		return fmt.Sprintf("{inventario:{items:[%s],total:%d}}", strings.Join(items, ","), total)
	}
	for _, c := range []struct {
		nombre string
		vars   obj
		want   string
	}{
		{"todos, por nombre, también sin stock", nil, pagina(3, fra, lot, sin)},
		{"bajo", obj{"s": "BAJO"}, pagina(1, sin)},
		{"agotado", obj{"s": "AGOTADO"}, pagina(1, lot)},
		{"sin tildes ni mayúsculas", obj{"b": "TECNICO  lapiz"}, pagina(1, fra)},
		{"por código", obj{"b": "fra"}, pagina(1, fra)},
		{"el comodín se busca literal", obj{"b": "%"}, pagina(1, fra)},
		{"búsqueda vacía", obj{"b": "  "}, pagina(3, fra, lot, sin)},
		{"otra categoría", obj{"c": uuid.NewString()}, pagina(0)},
		{"segunda página", obj{"p": 1, "n": 2}, pagina(3, sin)},
		{"página llena", obj{"n": 2}, pagina(3, fra, lot)},
		{"después del final", obj{"p": 9}, pagina(3)},
	} {
		comprobar(t, c.nombre, a.leer(t, tA, "almacenero", qInventario, con(e, c.vars)), c.want)
	}
	const conteos = `query($e: ID!) { conteosPorEstado(establecimientoId: $e) { todos bajo agotado } }`
	comprobar(t, "conteos", a.leer(t, tA, "cajero", conteos, e), "{conteosPorEstado:{agotado:1,bajo:1,todos:3}}")

	// Un inactivo solo se ve si le queda stock.
	a.sql(t, tA, `UPDATE r_productos SET activo = false WHERE id IN ($1, $2)`, ref(tA, "LOT"), ref(tA, "SIN"))
	comprobar(t, "inactivos", a.leer(t, tA, "almacenero", qInventario, e), pagina(2, fra, sin))

	// Otra empresa no ve nada de esta, ni pidiendo su establecimiento.
	comprobar(t, "otra empresa", a.leer(t, tB, "almacenero", qInventario, e), pagina(0))
	comprobar(t, "conteos de otra empresa", a.leer(t, tB, "almacenero", conteos, e), "{conteosPorEstado:{agotado:0,bajo:0,todos:0}}")
}

// El costo solo lo ven owner, admin, almacenero y reportes; null para vendedor
// y cajero (R647).
func TestGraphQL_Costos(t *testing.T) {
	a := nuevaAPI(t)
	a.ingresar(t, linea(tA, "SIN/UND", "5", "costoUnitario", "2.5")).estado(201)
	const q = `query($e: ID!) { inventario(establecimientoId: $e, buscar: "SIN") { items { fisicoBase costoPromedio } }
		movimientos { items { cantidadBase costoUnitario } } }`
	for rol, costo := range map[string]string{
		"empresa-owner": "2.5", "empresa-admin": "2.5", "almacenero": "2.5", "reportes-lectura": "2.5", "vendedor": "null", "cajero": "null",
	} {
		comprobar(t, rol, a.leer(t, tA, rol, q, obj{"e": ref(tA, "EST")}),
			"{inventario:{items:[{costoPromedio:"+costo+",fisicoBase:5}]},movimientos:{items:[{cantidadBase:5,costoUnitario:"+costo+"}]}}")
	}
}

// _entities de una página de BuscarParaVenta: una consulta SQL para todas las
// existencias, aunque haya productos sin fila, y otra para sus lotes. Los
// establecimientos del usuario se leen una vez por petición (H-INV-11).
func TestGraphQL_EntidadesEnUnaConsulta(t *testing.T) {
	a := nuevaAPI(t)
	a.ingresar(t, linea(tA, "SIN/UND", "8")).estado(201)
	a.ingresarEn(t, "EST2", linea(tA, "SIN/UND", "2"))
	a.lote(t, "L1", "4", nil)
	a.lote(t, "VENCIDO", "3", "2020-01-01")
	reps := []obj{}
	for _, id := range []string{ref(tA, "SIN"), ref(tA, "LOT"), ref(tA, "FRA"), ref(tA, "SIN"), "no-es-uuid"} {
		reps = append(reps, obj{"__typename": "Producto", "id": id})
	}
	for range 45 {
		reps = append(reps, obj{"__typename": "Producto", "id": uuid.NewString()})
	}
	vars := obj{"r": reps, "e": ref(tA, "EST"), "e2": ref(tA, "EST2")}
	entidades := func(tid uuid.UUID, campos string) []any {
		t.Helper()
		a.sqls.tomar()
		extra := ""
		if strings.Contains(campos, "$e2") {
			extra = ", $e2: ID!"
		}
		r := a.graphql(t, a.tokenDe(tid, subTodos, "vendedor"), `query($r: [_Any!]!, $e: ID!`+extra+`) { _entities(representations: $r) { ... on Producto { `+campos+` } } }`, vars)
		if len(r.Errors) > 0 {
			t.Fatalf("%+v", r.Errors)
		}
		return r.Data["_entities"].([]any)
	}
	texto := func(v any) string { b, _ := json.Marshal(v); return strings.ReplaceAll(string(b), `"`, "") }

	const venta = `id existencias(establecimientoId: $e) { disponibleBase estado }`
	es := entidades(tA, venta)
	comprobar(t, "SQL de BuscarParaVenta", a.sqls.tomar(), "AsignacionDeUsuario ExistenciasPorClave")
	if len(es) != 50 || es[4] != nil {
		t.Fatalf("%d entidades; un id inválido: %v", len(es), es[4])
	}
	comprobar(t, "SIN", texto(es[0].(obj)["existencias"]), "{disponibleBase:8,estado:OK}")
	comprobar(t, "LOT", texto(es[1].(obj)["existencias"]), "{disponibleBase:7,estado:OK}")
	comprobar(t, "sin fila (R350)", texto(es[2].(obj)["existencias"]), "null")
	comprobar(t, "repetido", texto(es[3]), texto(es[0]))
	comprobar(t, "desconocido", texto(es[5].(obj)["existencias"]), "null")

	// Dos alias, con sus lotes: todos los establecimientos en un solo lote de cada tipo.
	es = entidades(tA, `a: existencias(establecimientoId: $e) { fisicoBase lotes { codigo } todos: lotes(vigentes: false) { codigo situacion } }
		b: existencias(establecimientoId: $e2) { fisicoBase lotes { codigo } }
		existenciasPorEstablecimiento { establecimiento { id } fisicoBase }`)
	comprobar(t, "SQL con lotes", a.sqls.tomar(), "AsignacionDeUsuario ExistenciasDeProductos ExistenciasPorClave LotesDeExistencias LotesDeExistencias")
	comprobar(t, "LOT con lotes", texto(es[1].(obj)["a"]), "{fisicoBase:7,lotes:[{codigo:L1}],todos:[{codigo:VENCIDO,situacion:VENCIDO},{codigo:L1,situacion:VIGENTE}]}")
	comprobar(t, "SIN en EST2", texto(es[0].(obj)["b"]), "{fisicoBase:2,lotes:[]}")
	comprobar(t, "por establecimiento", texto(es[0].(obj)["existenciasPorEstablecimiento"]),
		"[{establecimiento:{id:"+ref(tA, "EST")+"},fisicoBase:8},{establecimiento:{id:"+ref(tA, "EST2")+"},fisicoBase:2}]")
	comprobar(t, "sin existencias", texto(es[5].(obj)["existenciasPorEstablecimiento"]), "[]")

	// RLS: otra empresa, con los mismos ids, no ve nada.
	for _, e := range entidades(tB, venta) {
		if e != nil && e.(obj)["existencias"] != nil {
			t.Fatalf("otra empresa ve %v", e)
		}
	}

	// La entidad de la suscripción no toca la BD.
	a.sqls.tomar()
	comprobar(t, "StockEstablecimiento", a.leer(t, tA, "cajero", `query($r: [_Any!]!) { _entities(representations: $r) { ... on StockEstablecimiento { establecimiento { id } } } }`,
		obj{"r": []obj{{"__typename": "StockEstablecimiento", "establecimientoId": ref(tA, "EST")}}}), "{_entities:[{establecimiento:{id:EST}}]}")
	comprobar(t, "SQL de la suscripción", a.sqls.tomar(), "")
}

func TestGraphQL_Lotes(t *testing.T) {
	a := nuevaAPI(t)
	hoy := dominio.FechaLima(time.Now())
	for _, l := range []struct {
		codigo string
		vence  any
	}{{"SIN-FECHA", nil}, {"LEJOS", hoy.MasDias(31)}, {"LIMITE", hoy.MasDias(30)}, {"HOY", hoy}, {"AYER", hoy.MasDias(-1)}} {
		a.lote(t, l.codigo, "2", l.vence)
	}
	a.alta(t, tA, "/movimientos", obj{"tipo": "RETIRO", "establecimientoId": ref(tA, "EST"), "motivoCodigo": "MERMA", "lineas": []obj{linea(tA, "LOT/UND", "2")}}).estado(201)
	const q = `query($s: SituacionLote, $c: Boolean, $a: Boolean, $e: ID, $p: Int = 0, $n: Int = 50) {
		lotes(situacion: $s, conStock: $c, activo: $a, establecimientoId: $e, pagina: $p, tamano: $n) { total items { codigo situacion } } }`
	codigos := func(vars obj) string {
		t.Helper()
		r := a.graphql(t, a.token(tA), q, vars)
		if len(r.Errors) > 0 {
			t.Fatalf("%+v", r.Errors)
		}
		l := r.Data["lotes"].(obj)
		out := []string{fmt.Sprint(l["total"])}
		for _, x := range l["items"].([]any) {
			out = append(out, fmt.Sprint(x.(obj)["codigo"], "=", x.(obj)["situacion"]))
		}
		return strings.Join(out, " ")
	}
	const vigentes = "LEJOS=VIGENTE SIN-FECHA=VIGENTE"
	comprobar(t, "todos", codigos(obj{"a": true}), "5 AYER=VENCIDO HOY=POR_VENCER LIMITE=POR_VENCER "+vigentes)
	comprobar(t, "vencidos", codigos(obj{"s": "VENCIDO", "a": true}), "1 AYER=VENCIDO")
	comprobar(t, "por vencer", codigos(obj{"s": "POR_VENCER", "a": true}), "2 HOY=POR_VENCER LIMITE=POR_VENCER")
	comprobar(t, "vigentes", codigos(obj{"s": "VIGENTE", "a": true}), "2 "+vigentes)
	comprobar(t, "página", codigos(obj{"a": true, "p": 1, "n": 2}), "5 LIMITE=POR_VENCER LEJOS=VIGENTE")
	comprobar(t, "otro establecimiento", codigos(obj{"e": ref(tA, "EST2")}), "0")
	// El retiro salió de HOY: a igual orden, el no vencido que vence antes.
	comprobar(t, "con stock", codigos(obj{"c": true, "a": true}), "4 AYER=VENCIDO LIMITE=POR_VENCER "+vigentes)

	id := a.ver(t, `SELECT id::text FROM lotes WHERE codigo = 'HOY'`)
	a.llamar(t, http.MethodPost, "/lotes/"+id+"/desactivar", a.token(tA), nil).estado(204)
	comprobar(t, "inactivos", codigos(obj{"a": false}), "1 HOY=POR_VENCER")
	comprobar(t, "activos e inactivos", codigos(obj{"a": nil}), "5 AYER=VENCIDO HOY=POR_VENCER LIMITE=POR_VENCER "+vigentes)
}

func TestGraphQL_KardexYTransferencias(t *testing.T) {
	a := nuevaAPI(t)
	a.ingresar(t, linea(tA, "SIN/CJ", "2", "costoUnitario", "12")).estado(201)
	a.lote(t, "L1", "9", "2099-12-31")
	a.transferir(t, "EST", "EST2", conGuia(), linea(tA, "SIN/UND", "4"), linea(tA, "LOT/UND", "5")).estado(201)
	a.transferir(t, "EST2", "EST", sinGuia(), linea(tA, "SIN/UND", "1")).estado(201)

	const campos = `total items { tipo producto { id } establecimiento { id } cantidadBase saldoBase lote { codigo fechaVencimiento } unidadOrigen { id } cantidadOrigen documento { tipo motivoCodigo } }`
	a.sqls.tomar()
	comprobar(t, "kardex de SIN en EST", a.leer(t, tA, "almacenero", `query($e: ID, $p: ID) { movimientos(establecimientoId: $e, productoId: $p) { `+campos+` } }`,
		obj{"e": ref(tA, "EST"), "p": ref(tA, "SIN")}), "{movimientos:{items:["+strings.Join([]string{
		"{cantidadBase:1,cantidadOrigen:1,documento:{motivoCodigo:null,tipo:TRANSFERENCIA},establecimiento:{id:EST},lote:null,producto:{id:SIN},saldoBase:21,tipo:TRANSFERENCIA_INGRESO,unidadOrigen:{id:" + ref(tA, "SIN/UND") + "}}",
		"{cantidadBase:-4,cantidadOrigen:4,documento:{motivoCodigo:null,tipo:TRANSFERENCIA},establecimiento:{id:EST},lote:null,producto:{id:SIN},saldoBase:20,tipo:TRANSFERENCIA_SALIDA,unidadOrigen:{id:" + ref(tA, "SIN/UND") + "}}",
		"{cantidadBase:24,cantidadOrigen:2,documento:{motivoCodigo:STOCK_INICIAL,tipo:INGRESO_LIBRE},establecimiento:{id:EST},lote:null,producto:{id:SIN},saldoBase:24,tipo:INGRESO_LIBRE,unidadOrigen:{id:SIN/CJ}}",
	}, ",")+"],total:3}}")
	comprobar(t, "SQL del kardex", a.sqls.tomar(), "AsignacionDeUsuario DocumentosPorIds MovimientosPagina")

	const porTipo = `query($t: [TipoMovimiento!], $d: Date, $h: Date) { movimientos(tipo: $t, desde: $d, hasta: $h) { total } }`
	hoy := dominio.FechaLima(time.Now())
	for nombre, c := range map[string]struct {
		vars obj
		want int
	}{
		"todos":              {nil, 8},
		"por tipo":           {obj{"t": []string{"TRANSFERENCIA_SALIDA", "INGRESO_LIBRE"}}, 5},
		"hoy":                {obj{"d": hoy, "h": hoy}, 8},
		"hasta ayer":         {obj{"h": hoy.MasDias(-1)}, 0},
		"desde mañana":       {obj{"d": hoy.MasDias(1), "h": hoy.MasDias(2)}, 0},
		"el rango más largo": {obj{"d": hoy.MasDias(-365)}, 8},
	} {
		comprobar(t, nombre, a.leer(t, tA, "vendedor", porTipo, c.vars), fmt.Sprintf("{movimientos:{total:%d}}", c.want))
	}

	const transferencias = `query($e: ID, $g: EstadoGuia) { transferencias(establecimientoId: $e, estadoGuia: $g) { total items {
		origen { id } destino { id } guia { guiaId estado serie numero } movimientos { cantidadBase lote { codigo } } } } }`
	const (
		conG = "{destino:{id:EST2},guia:{estado:PENDIENTE,guiaId:null,numero:null,serie:null},movimientos:[{cantidadBase:-4,lote:null},{cantidadBase:-5,lote:{codigo:L1}},{cantidadBase:4,lote:null},{cantidadBase:5,lote:{codigo:L1}}],origen:{id:EST}}"
		sinG = "{destino:{id:EST},guia:null,movimientos:[{cantidadBase:-1,lote:null},{cantidadBase:1,lote:null}],origen:{id:EST2}}"
	)
	a.sqls.tomar()
	comprobar(t, "transferencias", a.leer(t, tA, "almacenero", transferencias, obj{"e": ref(tA, "EST2")}), "{transferencias:{items:["+sinG+","+conG+"],total:2}}")
	comprobar(t, "SQL de transferencias", a.sqls.tomar(), "AsignacionDeUsuario LotesPorIds MovimientosDeDocumentos TransferenciasPagina")
	comprobar(t, "por guía", a.leer(t, tA, "almacenero", transferencias, obj{"g": "PENDIENTE"}), "{transferencias:{items:["+conG+"],total:1}}")

	const delDia = `query($e: ID!, $n: Int = 20) { movimientosHoy(establecimientoId: $e, tamano: $n) { total items {
		tipo referencia { tipo valor numero } establecimientoDestino { id } movimientos { cantidadBase } } } }`
	comprobar(t, "documentos del día de EST2", a.leer(t, tA, "cajero", delDia, obj{"e": ref(tA, "EST2"), "n": 1}),
		"{movimientosHoy:{items:[{establecimientoDestino:{id:EST},movimientos:[{cantidadBase:-1},{cantidadBase:1}],referencia:null,tipo:TRANSFERENCIA}],total:2}}")
	comprobar(t, "documentos de otra empresa", a.leer(t, tB, "cajero", delDia, obj{"e": ref(tA, "EST2")}), "{movimientosHoy:{items:[],total:0}}")
	comprobar(t, "kardex de otra empresa", a.leer(t, tB, "vendedor", porTipo, nil), "{movimientos:{total:0}}")

	// Con el módulo apagado queda el histórico, sin existencias ni lotes (R649).
	a.modulo(t, false, 2)
	comprobar(t, "apagado", a.leer(t, tA, "almacenero", `query($e: ID!, $r: [_Any!]!) {
		estadoInventario inventario(establecimientoId: $e) { total items { fisicoBase } } conteosPorEstado(establecimientoId: $e) { todos } lotes { total }
		movimientos { total } transferencias { total } conteoInicial { establecimientos { cerrado } }
		_entities(representations: $r) { ... on Producto { existencias(establecimientoId: $e) { fisicoBase } existenciasPorEstablecimiento { fisicoBase } } } }`,
		obj{"e": ref(tA, "EST"), "r": []obj{{"__typename": "Producto", "id": ref(tA, "SIN")}}}),
		"{_entities:[{existencias:null,existenciasPorEstablecimiento:[]}],conteoInicial:null,conteosPorEstado:{todos:0},estadoInventario:APAGADO,inventario:{items:[],total:0},lotes:{total:0},movimientos:{total:8},transferencias:{total:2}}")
}

func TestGraphQL_ConteoInicial(t *testing.T) {
	a := nuevaAPI(t)
	a.ingresar(t, linea(tA, "SIN/UND", "8"), linea(tA, "FRA/UND", "1")).estado(201)
	const q = `{ estadoInventario conteoInicial { establecimientos { establecimiento { id } cerrado contados porContar totalAvisos avisos { producto { id } motivo } } } }`
	comprobar(t, "activo", a.leer(t, tA, "vendedor", q, nil), "{conteoInicial:null,estadoInventario:ACTIVO}")
	a.modulo(t, false, 2)
	a.modulo(t, true, 3)
	a.inicial(t, conteo(tA, "SIN", "7")).estado(201)
	const est2 = "{avisos:[],cerrado:false,contados:0,establecimiento:{id:EST2},porContar:0,totalAvisos:0}"
	comprobar(t, "en curso", a.leer(t, tA, "vendedor", q, nil),
		"{conteoInicial:{establecimientos:[{avisos:[{motivo:SIN_CONTAR,producto:{id:FRA}}],cerrado:false,contados:1,establecimiento:{id:EST},porContar:1,totalAvisos:1},"+est2+"]},estadoInventario:INICIALIZANDO}")
	a.inicial(t, conteo(tA, "FRA", "0")).estado(201)
	a.cerrar(t, "EST", obj{}).estado(200)
	comprobar(t, "un establecimiento cerrado", a.leer(t, tA, "vendedor", q, nil),
		"{conteoInicial:{establecimientos:[{avisos:[],cerrado:true,contados:2,establecimiento:{id:EST},porContar:0,totalAvisos:0},"+est2+"]},estadoInventario:INICIALIZANDO}")
}

func TestGraphQL_Errores(t *testing.T) {
	a := nuevaAPI(t)
	tok := a.token(tA)
	hoy := dominio.FechaLima(time.Now())
	for nombre, c := range map[string]struct{ token, consulta, want string }{
		"sin permiso":          {a.idp.Firmar(a.idp.Usuario(tA)), `{ estadoInventario }`, "FORBIDDEN: No tiene permiso para esta operación."},
		"sin permiso, entidad": {a.idp.Firmar(a.idp.Usuario(tA)), `{ _entities(representations: [{__typename: "Producto", id: "x"}]) { __typename } }`, "FORBIDDEN: No tiene permiso para esta operación."},
		"id":                   {tok, `{ inventario(establecimientoId: "x", marcaId: "y") { total } }`, "BAD_USER_INPUT: establecimientoId: Identificador inválido.; marcaId: Identificador inválido."},
		"id en la entidad":     {tok, `{ _entities(representations: [{__typename: "Producto", id: "` + ref(tA, "SIN") + `"}]) { ... on Producto { existencias(establecimientoId: "x") { estado } } } }`, "BAD_USER_INPUT: establecimientoId: Identificador inválido."},
		"tamaño":               {tok, `{ lotes(tamano: 101, pagina: -1) { total } }`, "BAD_USER_INPUT: pagina: Fuera de rango.; tamano: Debe estar entre 1 y 100."},
		"página enorme":        {tok, `{ movimientos(pagina: 2147483647) { total } }`, "BAD_USER_INPUT: pagina: Fuera de rango."},
		"rango al revés":       {tok, `{ movimientos(desde: "2026-02-02", hasta: "2026-02-01") { total } }`, "BAD_USER_INPUT: desde: No puede ser posterior a la fecha final."},
		"más de un año":        {tok, `{ transferencias(desde: "` + string(hoy.MasDias(-366)) + `") { total } }`, "BAD_USER_INPUT: desde: El rango máximo es de un año."},
		"fecha que no existe":  {tok, `{ movimientos(desde: "2026-02-30") { total } }`, "BAD_USER_INPUT: fecha: No es una fecha válida (AAAA-MM-DD)."},
		"búsqueda larga":       {tok, `{ inventario(establecimientoId: "` + ref(tA, "EST") + `", buscar: "` + strings.Repeat("a", 201) + `") { total } }`, "BAD_USER_INPUT: buscar: Máximo 200 caracteres."},
	} {
		comprobar(t, nombre, a.fallo(t, c.token, c.consulta, nil), c.want)
	}
}

// Un fallo de la BD no se cuenta al cliente.
func TestGraphQL_ErrorInterno(t *testing.T) {
	a := nuevaAPI(t)
	a.sqls.bd.Close()
	comprobar(t, "BD caída", a.fallo(t, a.token(tA), `{ movimientos { total } }`, nil), "INTERNAL: Error interno.")
}

// Tras una carga masiva (estadísticas viejas), también con el plan genérico al
// que pasa PostgreSQL desde la sexta ejecución en una conexión.
func TestGraphQL_CatalogoGrande(t *testing.T) {
	a := montarAPI(t)
	a.sql(t, tA, `INSERT INTO r_productos (tenant_id, id, codigo, nombre, controla_lotes, stock_minimo, categoria_id, activo, version)
	              SELECT '{T}', gen_random_uuid(), 'P'||n, 'Producto técnico '||n, false, 5, '{CAT}', true, 1 FROM generate_series(1, 8000) n`)
	a.sql(t, tA, `INSERT INTO existencias (tenant_id, producto_id, establecimiento_id, fisico, reservado)
	              SELECT '{T}', id, $1, 10, 0 FROM r_productos WHERE codigo LIKE 'P%'`, ref(tA, "EST"))
	for _, q := range []string{
		`query($e: ID!) { inventario(establecimientoId: $e, buscar: "tecnico") { total items { estado } } }`,
		`query($e: ID!) { conteosPorEstado(establecimientoId: $e) { todos } }`,
	} {
		for i := range 8 {
			ini := time.Now()
			if r := a.graphql(t, a.token(tA), q, obj{"e": ref(tA, "EST")}); len(r.Errors) > 0 {
				t.Fatalf("%+v", r.Errors)
			}
			if d := time.Since(ini); d > time.Second {
				t.Errorf("ejecución %d: %s\n%s", i+1, d, q)
			}
		}
	}
}
