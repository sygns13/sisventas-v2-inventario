// Establecimientos asignados al usuario (07-inventario T11; H-INV-11, INV-R9).
package integracion_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	natsapi "github.com/sygns13/sisventas-v2-inventario/internal/adaptadores/nats"
)

// asignar publica el usuario como Organización, con esos establecimientos de A.
func (a *api) asignar(t *testing.T, sub string, version int, estado string, todos bool, ests ...string) {
	t.Helper()
	ids := []string{}
	for _, e := range ests {
		ids = append(ids, ref(tA, e))
	}
	if err := a.aplicar(t, tA, natsapi.TipoUsuarioActualizado, obj{
		"usuarioId": sub, "estado": estado, "todosEstablecimientos": todos, "establecimientoIds": ids, "version": version,
	}); err != nil {
		t.Fatal(err)
	}
}

// Los usuarios de la matriz, por su sub: los que tienen EST, todos o ninguno, y
// los que la réplica no deja pasar.
var (
	usuAsignado, usuInvitado, usuTodos    = ref(tA, "u1"), ref(tA, "u2"), ref(tA, "u3")
	usuNinguno, usuInactivo, usuSinPerfil = ref(tA, "u4"), ref(tA, "u5"), ref(tA, "u6")
)

func (a *api) sembrarUsuarios(t *testing.T) {
	t.Helper()
	a.asignar(t, usuAsignado, 1, "ACTIVO", false, "EST")
	a.asignar(t, usuInvitado, 1, "INVITADO", false, "EST")
	a.asignar(t, usuTodos, 1, "ACTIVO", true)
	a.asignar(t, usuNinguno, 1, "ACTIVO", false)
	a.asignar(t, usuInactivo, 1, "INACTIVO", true)
}

const (
	noAsignado = "No tiene asignado ese establecimiento."
	sinPerfil  = "Su usuario no está habilitado en Inventario. Avise al administrador de su empresa."
)

// huella: todo lo que un comando puede cambiar.
func (a *api) huella(t *testing.T) string {
	t.Helper()
	return strings.Join([]string{
		a.ver(t, verExistencias), a.ver(t, verLotes), a.ver(t, "SELECT count(*)::text FROM documentos_movimiento"), a.ver(t, "SELECT count(*)::text FROM movimientos"),
		a.ver(t, "SELECT establecimiento_id::text FROM conteo_inicial"), a.ver(t, "SELECT count(*)::text FROM conteo_inicial_lineas"),
		a.ver(t, verEstado), fmt.Sprint(len(a.eventos(t))),
	}, "\n")
}

// rechazado exige un 403 con ese detalle y que no cambió nada.
func (a *api) rechazado(t *testing.T, que string, r resp, detalle, antes string) {
	t.Helper()
	if d := r.json(); r.Code != http.StatusForbidden || d["detail"] != detalle {
		t.Errorf("%s: %d %s, se esperaba 403 %q", que, r.Code, r.Body, detalle)
	}
	if h := a.huella(t); h != antes {
		t.Errorf("%s: el rechazo dejó cambios:\n%s\n---\n%s", que, antes, h)
	}
}

// Un almacenero con solo EST asignado retira en EST2: 403, y no cambia nada. Al
// asignárselo, el mismo token pasa; al quitárselo, deja de pasar.
func TestINVR9_RetiroNoAsignado(t *testing.T) {
	a := nuevaAPI(t)
	a.ingresarEn(t, "EST2", linea(tA, "SIN/UND", "10"))
	a.asignar(t, usuAsignado, 1, "ACTIVO", false, "EST")
	tok := a.tokenDe(tA, usuAsignado, "almacenero")
	retirar := func() resp {
		return a.llamar(t, http.MethodPost, "/movimientos", tok, obj{"tipo": "RETIRO", "establecimientoId": ref(tA, "EST2"), "motivoCodigo": "MERMA",
			"lineas": []obj{linea(tA, "SIN/UND", "4")}}, "Idempotency-Key", uuid.NewString())
	}
	a.rechazado(t, "sin asignar", retirar(), noAsignado, a.huella(t))
	a.asignar(t, usuAsignado, 2, "ACTIVO", false, "EST", "EST2")
	comprobar(t, "asignado", retirar().movs(), "-4→6")
	a.asignar(t, usuAsignado, 3, "ACTIVO", false, "EST")
	a.rechazado(t, "quitado", retirar(), noAsignado, a.huella(t))
	a.cuadrar(t)
}

// Cada comando × cada usuario × un establecimiento suyo y uno ajeno. Rige para
// todos los roles.
func TestINVR9_Comandos(t *testing.T) {
	a := nuevaAPI(t)
	a.sembrarUsuarios(t)
	for _, est := range []string{"EST", "EST2"} {
		a.ingresarEn(t, est, linea(tA, "SIN/UND", "1000"), linea(tA, "LOT/UND", "10", "loteNuevo", obj{"codigo": "L-" + est}))
	}
	// vacio: un lote nuevo sin existencias, para desactivarlo.
	vacio := func(est string) string {
		id := uuid.NewString()
		a.sql(t, tA, `INSERT INTO lotes (id, tenant_id, producto_id, establecimiento_id, codigo, fecha_ingreso, orden) VALUES ($1::uuid, '{T}', $2, $3, $1::uuid::text, '2026-12-01', 9)`,
			id, ref(tA, "FRA"), ref(tA, est))
		return id
	}
	lote := func(est string) string { return a.ver(t, "SELECT id::text FROM lotes WHERE codigo = 'L-"+est+"'") }
	comandos := map[string]func(tok, est string) resp{
		"retiro": func(tok, est string) resp {
			return a.llamar(t, http.MethodPost, "/movimientos", tok, obj{"tipo": "RETIRO", "establecimientoId": ref(tA, est), "motivoCodigo": "MERMA",
				"lineas": []obj{linea(tA, "SIN/UND", "1")}}, "Idempotency-Key", uuid.NewString())
		},
		"ingreso": func(tok, est string) resp {
			return a.llamar(t, http.MethodPost, "/movimientos", tok, obj{"tipo": "INGRESO_LIBRE", "establecimientoId": ref(tA, est), "motivoCodigo": "DEVOLUCION",
				"lineas": []obj{linea(tA, "SIN/UND", "1")}}, "Idempotency-Key", uuid.NewString())
		},
		"ajuste": func(tok, est string) resp {
			return a.llamar(t, http.MethodPost, "/ajustes", tok, obj{"establecimientoId": ref(tA, est), "motivoCodigo": "CONTEO",
				"lineas": []obj{conteo(tA, "SIN", "500")}}, "Idempotency-Key", uuid.NewString())
		},
		// El destino, CERRADO, no es de nadie salvo de quien tiene todos.
		"transferencia": func(tok, est string) resp {
			return a.llamar(t, http.MethodPost, "/transferencias", tok, obj{"origenId": ref(tA, est), "destinoId": ref(tA, "CERRADO"), "guia": sinGuia(),
				"lineas": []obj{linea(tA, "SIN/UND", "1")}}, "Idempotency-Key", uuid.NewString())
		},
		"editar lote": func(tok, est string) resp {
			v := a.ver(t, "SELECT version::text FROM lotes WHERE codigo = 'L-"+est+"'")
			return a.llamar(t, http.MethodPut, "/lotes/"+lote(est), tok, obj{"codigo": "L-" + est, "fechaVencimiento": "2099-01-0" + fmt.Sprint(1+len(v)%2)}, "If-Match", `"`+v+`"`)
		},
		"ordenar lotes": func(tok, est string) resp {
			return a.llamar(t, http.MethodPut, "/lotes/orden", tok, obj{"productoId": ref(tA, "LOT"), "establecimientoId": ref(tA, est), "loteIds": []string{lote(est)}})
		},
		"desactivar lote": func(tok, est string) resp {
			return a.llamar(t, http.MethodPost, "/lotes/"+a.ver(t, "SELECT id::text FROM lotes WHERE activo AND producto_id = '"+ref(tA, "FRA")+"' AND establecimiento_id = '"+ref(tA, est)+"' LIMIT 1")+"/desactivar", tok, nil)
		},
	}
	for nombre, comando := range comandos {
		for _, c := range []struct {
			que, sub, rol, propio, ajeno string // "" = se acepta
		}{
			{"asignado", usuAsignado, "almacenero", "", noAsignado},
			{"asignado, dueño", usuAsignado, "empresa-owner", "", noAsignado},
			{"invitado", usuInvitado, "almacenero", "", noAsignado},
			{"todos", usuTodos, "empresa-admin", "", ""},
			{"ninguno", usuNinguno, "empresa-owner", noAsignado, noAsignado},
			{"inactivo", usuInactivo, "almacenero", sinPerfil, sinPerfil},
			{"sin perfil", usuSinPerfil, "almacenero", sinPerfil, sinPerfil},
		} {
			for est, detalle := range map[string]string{"EST": c.propio, "EST2": c.ajeno} {
				vacio(est)
				que := nombre + ", " + c.que + ", " + est
				antes, r := a.huella(t), comando(a.tokenDe(tA, c.sub, c.rol), est)
				if detalle != "" {
					a.rechazado(t, que, r, detalle, antes)
				} else if r.Code/100 != 2 {
					t.Errorf("%s: %d %s", que, r.Code, r.Body)
				}
			}
		}
	}

	tok := a.tokenDe(tA, usuAsignado, "almacenero")
	antes := a.huella(t)
	// Uno que no existe responde igual que uno ajeno; quien tiene todos sí sabe que no existe.
	nada := uuid.NewString()
	cuerpo := obj{"tipo": "RETIRO", "establecimientoId": nada, "motivoCodigo": "MERMA", "lineas": []obj{linea(tA, "SIN/UND", "1")}}
	a.rechazado(t, "inexistente", a.llamar(t, http.MethodPost, "/movimientos", tok, cuerpo, "Idempotency-Key", uuid.NewString()), noAsignado, antes)
	a.llamar(t, http.MethodPost, "/movimientos", a.token(tA), cuerpo, "Idempotency-Key", uuid.NewString()).errores("establecimientoId")
	// Lo que mande el cliente no cuenta: un lote ajeno en la lista de su establecimiento.
	a.rechazado(t, "orden con un lote ajeno", a.llamar(t, http.MethodPut, "/lotes/orden", tok,
		obj{"productoId": ref(tA, "LOT"), "establecimientoId": ref(tA, "EST"), "loteIds": []string{lote("EST"), lote("EST2")}}), noAsignado, antes)
	// Un lote ajeno con la versión vieja: 403, no 412.
	a.rechazado(t, "lote ajeno, versión vieja", a.llamar(t, http.MethodPut, "/lotes/"+lote("EST2"), tok, obj{"codigo": "X"}, "If-Match", `"99"`), noAsignado, antes)
	// Hacia uno ajeno sí; desde uno ajeno hacia el suyo, no.
	traslado := func(de, hacia string) resp {
		return a.llamar(t, http.MethodPost, "/transferencias", tok, obj{"origenId": ref(tA, de), "destinoId": ref(tA, hacia), "guia": sinGuia(),
			"lineas": []obj{linea(tA, "SIN/UND", "1")}}, "Idempotency-Key", uuid.NewString())
	}
	a.rechazado(t, "traer de uno ajeno", traslado("EST2", "EST"), noAsignado, antes)
	traslado("EST", "EST2").estado(201)
	a.cuadrar(t)
}

// El cierre del conteo inicial, con el inventario INICIALIZANDO.
func TestINVR9_CierreDelConteo(t *testing.T) {
	a := nuevaAPI(t)
	a.sembrarUsuarios(t)
	a.ingresar(t, linea(tA, "SIN/UND", "5")).estado(201)
	a.modulo(t, false, 2)
	a.modulo(t, true, 3)
	cerrar := func(sub, est string) resp {
		return a.llamar(t, http.MethodPost, "/conteo-inicial/"+ref(tA, est)+"/cerrar", a.tokenDe(tA, sub, "almacenero"), aceptar)
	}
	antes := a.huella(t)
	for sub, detalle := range map[string]string{usuAsignado: noAsignado, usuInvitado: noAsignado, usuNinguno: noAsignado, usuInactivo: sinPerfil, usuSinPerfil: sinPerfil} {
		a.rechazado(t, "cierre de EST2", cerrar(sub, "EST2"), detalle, antes)
	}
	a.rechazado(t, "cierre de uno que no existe", cerrar(usuAsignado, "NADA"), noAsignado, antes)
	comprobar(t, "el suyo", cerrar(usuAsignado, "EST").conteoRes(), "INICIALIZANDO EST2")
	comprobar(t, "con todos", cerrar(usuTodos, "EST2").conteoRes(), "ACTIVO")
}

// Cada consulta × cada usuario × su establecimiento, uno ajeno y sin filtro.
func TestINVR9_Consultas(t *testing.T) {
	a := nuevaAPI(t)
	a.sembrarUsuarios(t)
	a.ingresar(t, linea(tA, "SIN/UND", "10"), linea(tA, "LOT/UND", "3", "loteNuevo", obj{"codigo": "L1"})).estado(201)
	a.ingresarEn(t, "EST2", linea(tA, "SIN/UND", "20"), linea(tA, "LOT/UND", "4", "loteNuevo", obj{"codigo": "L2"}))
	a.transferir(t, "EST", "EST2", sinGuia(), linea(tA, "SIN/UND", "1")).estado(201)
	a.transferir(t, "EST2", "EST", sinGuia(), linea(tA, "SIN/UND", "2")).estado(201)
	a.transferir(t, "EST2", "CERRADO", sinGuia(), linea(tA, "SIN/UND", "3")).estado(201)

	entidad := obj{"r": []obj{{"__typename": "Producto", "id": ref(tA, "SIN")}}}
	consultas := map[string]struct {
		q string
		// Lo que se ve de EST, de EST2, sin filtro con solo EST y sin filtro con todos ("" = exige uno).
		est, est2, suyos, todos string
	}{
		"inventario":       {`query($e: ID!) { inventario(establecimientoId: $e, buscar: "SIN") { total items { fisicoBase } } }`, "{inventario:{items:[{fisicoBase:11}],total:1}}", "{inventario:{items:[{fisicoBase:16}],total:1}}", "", ""},
		"conteosPorEstado": {`query($e: ID!) { conteosPorEstado(establecimientoId: $e) { todos } }`, "{conteosPorEstado:{todos:3}}", "{conteosPorEstado:{todos:3}}", "", ""},
		"movimientosHoy":   {`query($e: ID!) { movimientosHoy(establecimientoId: $e) { total } }`, "{movimientosHoy:{total:3}}", "{movimientosHoy:{total:4}}", "", ""},
		"lotes":            {`query($e: ID) { lotes(establecimientoId: $e) { total items { codigo } } }`, "{lotes:{items:[{codigo:L1}],total:1}}", "{lotes:{items:[{codigo:L2}],total:1}}", "{lotes:{items:[{codigo:L1}],total:1}}", "{lotes:{items:[{codigo:L1},{codigo:L2}],total:2}}"},
		"movimientos":      {`query($e: ID) { movimientos(establecimientoId: $e, tamano: 1) { total } }`, "{movimientos:{total:4}}", "{movimientos:{total:5}}", "{movimientos:{total:4}}", "{movimientos:{total:10}}"},
		"transferencias":   {`query($e: ID) { transferencias(establecimientoId: $e, tamano: 1) { total } }`, "{transferencias:{total:2}}", "{transferencias:{total:3}}", "{transferencias:{total:2}}", "{transferencias:{total:3}}"},
		"existencias": {`query($r: [_Any!]!, $e: ID!) { _entities(representations: $r) { ... on Producto { existencias(establecimientoId: $e) { fisicoBase lotes { codigo } } } } }`,
			"{_entities:[{existencias:{fisicoBase:11,lotes:[]}}]}", "{_entities:[{existencias:{fisicoBase:16,lotes:[]}}]}", "", ""},
		"por establecimiento": {`query($r: [_Any!]!) { _entities(representations: $r) { ... on Producto { existenciasPorEstablecimiento { establecimiento { id } fisicoBase } } } }`,
			"", "", "{_entities:[{existenciasPorEstablecimiento:[{establecimiento:{id:EST},fisicoBase:11}]}]}",
			"{_entities:[{existenciasPorEstablecimiento:[{establecimiento:{id:CERRADO},fisicoBase:3},{establecimiento:{id:EST},fisicoBase:11},{establecimiento:{id:EST2},fisicoBase:16}]}]}"},
	}
	vacias := map[string]string{
		"lotes": "{lotes:{items:[],total:0}}", "movimientos": "{movimientos:{total:0}}", "transferencias": "{transferencias:{total:0}}",
		"por establecimiento": "{_entities:[{existenciasPorEstablecimiento:[]}]}",
	}
	const prohibido, sinUsuario = "FORBIDDEN: " + noAsignado, "FORBIDDEN: " + sinPerfil
	for nombre, c := range consultas {
		for _, u := range []struct{ que, sub, rol, est, est2, libre string }{
			{"asignado", usuAsignado, "almacenero", c.est, prohibido, c.suyos},
			{"asignado, dueño", usuAsignado, "empresa-owner", c.est, prohibido, c.suyos},
			{"asignado, reportes", usuAsignado, "reportes-lectura", c.est, prohibido, c.suyos},
			{"invitado", usuInvitado, "vendedor", c.est, prohibido, c.suyos},
			{"todos", usuTodos, "cajero", c.est, c.est2, c.todos},
			{"ninguno", usuNinguno, "empresa-admin", prohibido, prohibido, vacias[nombre]},
			{"ninguno, reportes", usuNinguno, "reportes-lectura", c.est, c.est2, c.todos},
			{"inactivo", usuInactivo, "almacenero", sinUsuario, sinUsuario, sinUsuario},
			{"sin perfil", usuSinPerfil, "reportes-lectura", sinUsuario, sinUsuario, sinUsuario},
		} {
			for filtro, want := range map[string]string{"EST": u.est, "EST2": u.est2, "": u.libre} {
				if (filtro == "" && c.todos == "") || (filtro != "" && c.est == "") {
					continue
				}
				vars := obj{}
				if strings.Contains(c.q, "$r") {
					vars = con(entidad, nil)
				}
				if filtro != "" {
					vars["e"] = ref(tA, filtro)
				}
				if got := a.responde(t, a.tokenDe(tA, u.sub, u.rol), c.q, vars); got != want {
					t.Errorf("%s, %s, filtro %q:\n  fue      %s\n  esperado %s", nombre, u.que, filtro, got, want)
				}
			}
		}
	}

	// Una transferencia que llega al suyo se ve completa, con los dos lados.
	comprobar(t, "los dos lados", a.responde(t, a.tokenDe(tA, usuAsignado, "almacenero"),
		`{ transferencias(tamano: 1) { items { origen { id } movimientos { cantidadBase establecimiento { id } } } } }`, nil),
		"{transferencias:{items:[{movimientos:[{cantidadBase:-2,establecimiento:{id:EST2}},{cantidadBase:2,establecimiento:{id:EST}}],origen:{id:EST2}}]}}")
	// Dos alias: el ajeno da error y el suyo se responde igual; una sola lectura de la asignación.
	a.sqls.tomar()
	r := a.graphql(t, a.tokenDe(tA, usuAsignado, "vendedor"), `query($r: [_Any!]!, $a: ID!, $b: ID!) { _entities(representations: $r) { ... on Producto {
		a: existencias(establecimientoId: $a) { fisicoBase } b: existencias(establecimientoId: $b) { fisicoBase } } } }`, con(entidad, obj{"a": ref(tA, "EST"), "b": ref(tA, "EST2")}))
	comprobar(t, "SQL", a.sqls.tomar(), "AsignacionDeUsuario ExistenciasPorClave")
	if b, _ := json.Marshal(r.Data); len(r.Errors) != 1 || r.Errors[0].Extensions["code"] != "FORBIDDEN" || string(b) != `{"_entities":[{"a":{"fisicoBase":"11"},"b":null}]}` {
		t.Errorf("dos alias: %s %+v", b, r.Errors)
	}
}

// Las consultas sin establecimiento, con volumen y los suyos casi vacíos: lo más
// lento para el filtro. Más de 5 veces, para llegar al plan genérico.
func TestINVR9_Volumen(t *testing.T) {
	a := montarAPI(t)
	a.asignar(t, usuAsignado, 1, "ACTIVO", false, "EST2")
	tok := a.tokenDe(tA, usuAsignado, "almacenero")
	a.sql(t, tA, `INSERT INTO lotes (id, tenant_id, producto_id, establecimiento_id, codigo, fecha_ingreso, orden)
	              SELECT gen_random_uuid(), '{T}', $1, CASE WHEN n % 4000 = 0 THEN $2::uuid ELSE $3::uuid END, 'V'||n, '2026-12-01', n FROM generate_series(1, 20000) n`,
		ref(tA, "LOT"), ref(tA, "EST2"), ref(tA, "EST"))
	a.sql(t, tA, `INSERT INTO documentos_movimiento (id, tenant_id, tipo, establecimiento_id, establecimiento_destino_id, creado_en)
	              SELECT gen_random_uuid(), '{T}', 'TRANSFERENCIA', $1, CASE WHEN n % 4000 = 0 THEN $2::uuid ELSE $3::uuid END, now() - n * interval '10 s' FROM generate_series(1, 20000) n`,
		ref(tA, "EST"), ref(tA, "EST2"), ref(tA, "CERRADO"))
	a.sql(t, tA, `INSERT INTO movimientos (id, tenant_id, documento_id, tipo, producto_id, establecimiento_id, cantidad_base, saldo_base, fecha_negocio, registrado_en)
	              SELECT gen_random_uuid(), '{T}', d.id, 'TRANSFERENCIA_SALIDA', $1, d.establecimiento_id, -1, 0, d.creado_en::date, d.creado_en
	                FROM documentos_movimiento d, generate_series(1, 5)`, ref(tA, "SIN"))
	for q, want := range map[string]string{
		`{ lotes { total } }`:          "{lotes:{total:5}}",
		`{ movimientos { total } }`:    "{movimientos:{total:0}}",
		`{ transferencias { total } }`: "{transferencias:{total:5}}",
	} {
		for i := range 8 {
			ini := time.Now()
			comprobar(t, q, a.responde(t, tok, q, nil), want)
			d := time.Since(ini)
			if i == 0 || i == 7 {
				t.Logf("%s, ejecución %d: %s", q, i+1, d)
			}
			if d > time.Second {
				t.Errorf("%s, ejecución %d: %s", q, i+1, d)
			}
		}
	}
}

// El estado y el avance del conteo inicial son de toda la empresa: se cierra
// entre todos.
func TestINVR9_ConteoInicialCompleto(t *testing.T) {
	a := nuevaAPI(t)
	a.sembrarUsuarios(t)
	a.modulo(t, false, 2)
	a.modulo(t, true, 3)
	for _, sub := range []string{usuAsignado, usuNinguno, usuSinPerfil} {
		comprobar(t, "avance", a.responde(t, a.tokenDe(tA, sub, "almacenero"), `{ estadoInventario conteoInicial { establecimientos { establecimiento { id } } } }`, nil),
			"{conteoInicial:{establecimientos:[{establecimiento:{id:EST}},{establecimiento:{id:EST2}}]},estadoInventario:INICIALIZANDO}")
	}
}
