// Comandos de Inventario (07-inventario T3): retiros e ingresos libres
// (H-INV-04), ajustes por conteo (H-INV-05) y lotes (H-INV-07), con las
// contrapartes v2 de los escenarios 5, 6 y 7 de la caracterización.
package integracion_test

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sygns13/sisventas-v2-libs-go/tenant"
	"github.com/sygns13/sisventas-v2-libs-go/testkit"

	natsapi "github.com/sygns13/sisventas-v2-inventario/internal/adaptadores/nats"
	"github.com/sygns13/sisventas-v2-inventario/internal/adaptadores/pg"
	"github.com/sygns13/sisventas-v2-inventario/internal/aplicacion"
)

var tA, tB = testkit.TenantA, testkit.TenantB

// H-INV-04: convierte a unidad base, valoriza al promedio ponderado (R596) y
// registra el kardex con su origen, su usuario y sus eventos.
func TestMovimientos_KardexYCosto(t *testing.T) {
	a := nuevaAPI(t)
	comprobar(t, "ingreso", a.ingresar(t, linea(tA, "SIN/CJ", "2", "costoUnitario", "36")).movs(), "24→24@3")
	comprobar(t, "promedio", a.ingresar(t, linea(tA, "SIN/UND", "12", "costoUnitario", "6")).movs(), "12→36@6")
	comprobar(t, "sin costo entra al promedio", a.ingresar(t, linea(tA, "SIN/UND", "4")).movs(), "4→40@4")
	r := a.retirar(t, linea(tA, "SIN/CJ", "0.5"), linea(tA, "SIN/UND", "1"))
	comprobar(t, "retiro", r.movs(), "-6→34@4 -1→33@4")
	comprobar(t, "existencia", a.ver(t, verExistencias), "SIN 33/0 @4 v4")
	d := r.json()
	if d["tipo"] != "RETIRO" || d["motivoCodigo"] != "MERMA" || d["guia"] != nil || d["esConteoInicial"] != false {
		t.Errorf("documento: %v", d)
	}
	comprobar(t, "kardex", a.ver(t, `SELECT concat_ws(' ', m.tipo, trim_scale(cantidad_base)::text, trim_scale(cantidad_origen)::text || 'x' || trim_scale(factor)::text,
		trim_scale(costo_promedio_resultante)::text, creado_por, fecha_negocio = (registrado_en AT TIME ZONE 'America/Lima')::date, registrado_en = creado_en)
		FROM movimientos m JOIN documentos_movimiento d ON d.id = m.documento_id WHERE m.documento_id = '`+d["id"].(string)+`'`),
		"RETIRO -1 1x1 4 sub-almacenero t t | RETIRO -6 0.5x12 4 sub-almacenero t t")
	// Un solo StockActualizado por existencia, con el estado final.
	comprobar(t, "eventos", a.nombres(t, 6), "MovimientoInventarioRegistrado StockActualizado")
	ev := a.eventos(t)[7]
	if ev.agregado != ref(tA, "SIN") || ev.version != 4 || ev.data["disponible"] != "33" || ev.data["minimo"] != "5" || ev.data["estado"] != "OK" || ev.data["costoPromedio"] != "4" {
		t.Errorf("StockActualizado: %+v", ev.data)
	}
	// El costo de reposición sale de la última compra (R596): esto no lo toca.
	comprobar(t, "reposición", a.ver(t, "SELECT costo::text FROM costos_reposicion"), "")
	// Sin ningún costo conocido, el movimiento queda sin costo.
	comprobar(t, "sin costo", a.ingresar(t, linea(tA, "FRA/UND", "1")).movs(), "1→1")
	comprobar(t, "primer costo conocido", a.ingresar(t, linea(tA, "FRA/UND", "1", "costoUnitario", "7")).movs(), "1→2@7")
	comprobar(t, "promedio desde el primero conocido", a.retirar(t, linea(tA, "FRA/UND", "1")).movs(), "-1→1@7")
	a.cuadrar(t)
}

// Escenario 6 (INV-11, L3): una salida mayor que lo disponible se rechaza,
// ahora contra el disponible (INV-R6), y 0 ya no se acepta.
func TestEscenario6_SalidaMayorQueElStock(t *testing.T) {
	a := nuevaAPI(t)
	a.ingresar(t, linea(tA, "SIN/UND", "10")).estado(201)
	l := a.lote(t, "L-47", "5", nil)
	a.lote(t, "L-48", "10", nil)
	antes, eventos := a.ver(t, verExistencias), len(a.eventos(t))

	if m := a.retirar(t, linea(tA, "SIN/UND", "11")).errores("lineas[0].disponible"); !strings.Contains(m, "Solo hay 10 UND disponibles") {
		t.Errorf("mensaje: %s", m)
	}
	a.retirar(t, linea(tA, "LOT/UND", "6", "loteId", l)).errores("lineas[0].disponible")
	a.retirar(t, linea(tA, "SIN/UND", "-3")).errores("lineas[0].cantidad")
	a.retirar(t, linea(tA, "SIN/UND", "0")).errores("lineas[0].cantidad")
	// Las líneas de un documento se acumulan, y si una falla no se registra ninguna.
	a.retirar(t, linea(tA, "LOT/UND", "1"), linea(tA, "SIN/UND", "6"), linea(tA, "SIN/UND", "5")).errores("lineas[2].disponible")
	// Un producto que nunca tuvo stock.
	a.retirar(t, linea(tA, "FRA/UND", "1")).errores("lineas[0].disponible")
	comprobar(t, "sin efectos", a.ver(t, verExistencias), antes)
	if n := len(a.eventos(t)); n != eventos {
		t.Errorf("%d eventos de más", n-eventos)
	}

	// Lo reservado por ventas en curso no se puede retirar.
	a.sql(t, tA, "UPDATE existencias SET reservado = 4 WHERE producto_id = $1", ref(tA, "SIN"))
	a.retirar(t, linea(tA, "SIN/UND", "7")).errores("lineas[0].disponible")
	comprobar(t, "todo lo disponible", a.retirar(t, linea(tA, "SIN/UND", "6")).movs(), "-6→4")
	a.cuadrar(t)
}

// Validaciones de H-INV-04 que necesitan las réplicas.
func TestMovimientos_Validaciones(t *testing.T) {
	a := nuevaAPI(t)
	l := a.lote(t, "L-1", "5", nil)
	ajena := linea(tA, "SIN/UND", "1")
	ajena["productoId"] = ref(tB, "SIN") // de otra empresa: no existe
	cruzada := linea(tA, "SIN/UND", "1")
	cruzada["productoUnidadId"] = ref(tA, "LOT/UND")
	a.ingresar(t, ajena, cruzada).errores("lineas[0].productoId", "lineas[1].productoUnidadId")
	a.ingresar(t, linea(tA, "LOT/UND", "1")).errores("lineas[0].loteId")
	a.ingresar(t, linea(tA, "SIN/UND", "1", "loteId", l)).errores("lineas[0].loteId")
	a.ingresar(t, linea(tA, "SIN/UND", "1", "loteNuevo", obj{"codigo": "X"})).errores("lineas[0].loteNuevo")
	a.ingresar(t, linea(tA, "LOT/UND", "1", "loteId", l, "loteNuevo", obj{"codigo": "X"})).errores("lineas[0].loteNuevo")
	a.ingresar(t, linea(tA, "LOT/UND", "1", "loteId", uuid.NewString())).errores("lineas[0].loteId")
	a.ingresar(t, linea(tA, "LOT/UND", "1", "loteNuevo", obj{"codigo": " ", "fechaVencimiento": "2027-02-30"})).errores("lineas[0].loteNuevo.codigo", "lineas[0].loteNuevo.fechaVencimiento")
	a.ingresar(t, linea(tA, "SIN/UND", "1", "costoUnitario", "-1")).errores("lineas[0].costoUnitario")
	a.retirar(t, linea(tA, "SIN/UND", "1", "costoUnitario", "1", "loteNuevo", obj{"codigo": "X"})).errores("lineas[0].costoUnitario", "lineas[0].loteNuevo")
	a.ingresar(t, linea(tA, "FRA/MIN", "0.4")).errores("lineas[0].cantidad") // 0 en unidad base
	a.ingresar(t, linea(tA, "SIN/CJ", "999999999999")).errores("lineas[0].cantidad")
	a.ingresar(t).errores("lineas")
	a.mover(t, "AJUSTE", "CONTEO", linea(tA, "SIN/UND", "1")).errores("tipo")
	a.mover(t, "RETIRO", "BONIFICACION", linea(tA, "SIN/UND", "1")).errores("motivoCodigo")
	a.mover(t, "RETIRO", "OTRO", linea(tA, "SIN/UND", "1")).errores("motivo")
	// El tope de numeric(18,6) en el saldo.
	a.ingresar(t, linea(tA, "SIN/UND", "999999999999.999999")).estado(201)
	a.ingresar(t, linea(tA, "SIN/UND", "1")).errores("lineas[0].cantidad")
	// R176: un establecimiento inactivo solo admite transferencias.
	for ruta, l := range map[string]obj{"/movimientos": linea(tA, "SIN/UND", "1"), "/ajustes": conteo(tA, "SIN", "1")} {
		for est, tid := range map[string]uuid.UUID{ref(tA, "CERRADO"): tA, ref(tB, "EST"): tA} {
			c := obj{"establecimientoId": est, "motivoCodigo": "CORRECCION", "lineas": []obj{l}}
			if ruta == "/movimientos" {
				c["tipo"], c["motivoCodigo"] = "INGRESO_LIBRE", "DEVOLUCION"
			}
			a.alta(t, tid, ruta, c).errores("establecimientoId")
		}
	}
	a.cuadrar(t)
}

// Retiro de un producto con lotes sin indicar cuál (R275) y lotes vencidos (INV-R4).
func TestRetiro_SeleccionDeLotes(t *testing.T) {
	a := nuevaAPI(t)
	a.lote(t, "SIN-FECHA", "4", nil)
	a.lote(t, "TARDE", "3", "2099-06-01")
	a.lote(t, "PRONTO", "5", "2099-01-01")
	vencido := a.lote(t, "VENCIDO", "9", "2020-01-01")
	// R598: sin orden manual todos empatan y rige FEFO.
	comprobar(t, "reparto", a.retirar(t, linea(tA, "LOT/CJ", "0.5")).movs(), "-5→16 -1→15")
	comprobar(t, "lotes", a.ver(t, verLotes), "PRONTO 0 2099-01-01 o1 activo v2 | SIN-FECHA 4 - o1 activo v1 | TARDE 2 2099-06-01 o1 activo v2 | VENCIDO 9 2020-01-01 o1 activo v1")
	// Un movimiento por lote, cada uno con su parte de la cantidad de origen.
	comprobar(t, "origen", a.ver(t, "SELECT trim_scale(cantidad_origen)::text FROM movimientos WHERE tipo = 'RETIRO'"), "0.083333 | 0.416667")
	comprobar(t, "eventos", a.nombres(t, 12), "MovimientoInventarioRegistrado LoteActualizado LoteActualizado StockActualizado")

	// Quedan 15, pero 9 están vencidos.
	if m := a.retirar(t, linea(tA, "LOT/UND", "7")).errores("lineas[0].disponible"); !strings.Contains(m, "Solo hay 6 UND disponibles en lotes sin vencer") {
		t.Errorf("mensaje: %s", m)
	}
	a.retirar(t, linea(tA, "LOT/UND", "1", "loteId", vencido)).errores("lineas[0].loteId")
	a.mover(t, "RETIRO", "VENCIMIENTO", linea(tA, "LOT/UND", "1")).errores("lineas[0].loteId")
	comprobar(t, "por vencimiento", a.mover(t, "RETIRO", "VENCIMIENTO", linea(tA, "LOT/UND", "9", "loteId", vencido)).movs(), "-9→6")
	a.cuadrar(t)
}

// Escenario 5 (INV-10, R274): se preserva el rechazo de negativos; el valor
// absoluto pasa a ser un conteo que registra la diferencia (H-INV-05).
func TestEscenario5_AjustePorConteo(t *testing.T) {
	a := nuevaAPI(t)
	a.ingresar(t, linea(tA, "SIN/UND", "10", "costoUnitario", "2")).estado(201)
	a.contar(t, conteo(tA, "SIN", "-5")).errores("lineas[0].cantidadContada")
	r := a.contar(t, conteo(tA, "SIN", "3"))
	comprobar(t, "de 10 a 3", r.movs(), "-7→3@2")
	if d := r.json(); d["tipo"] != "AJUSTE" || d["movimientos"].([]any)[0].(obj)["tipo"] != "AJUSTE" {
		t.Errorf("documento: %v", d)
	}
	comprobar(t, "de 3 a 12, en cajas", a.contar(t, conteo(tA, "SIN", "1", "productoUnidadId", ref(tA, "SIN/CJ"))).movs(), "9→12@2")

	// Sin ninguna diferencia (R604): documento guardado, sin movimientos ni eventos.
	n := len(a.eventos(t))
	r = a.contar(t, conteo(tA, "SIN", "12"), conteo(tA, "FRA", "0"))
	comprobar(t, "sin diferencia", r.movs(), "")
	comprobar(t, "guardado", a.ver(t, "SELECT tipo FROM documentos_movimiento WHERE id = '"+r.json()["id"].(string)+"'"), "AJUSTE")
	comprobar(t, "sin eventos", a.nombres(t, n), "")
	comprobar(t, "existencias", a.ver(t, verExistencias), "SIN 12/0 @2 v3")

	// Menos que lo reservado: 422 y nada cambia; justo lo reservado, sí.
	a.sql(t, tA, "UPDATE existencias SET reservado = 4")
	if m := a.contar(t, conteo(tA, "SIN", "3")).errores("lineas[0].cantidadContada"); !strings.Contains(m, "Hay 4 unidades reservadas por ventas en curso; reintente en unos segundos") {
		t.Errorf("mensaje: %s", m)
	}
	comprobar(t, "hasta lo reservado", a.contar(t, conteo(tA, "SIN", "4")).movs(), "-8→4@2")

	// Con lotes se cuenta por lote; la existencia se mueve con él.
	l1, l2 := a.lote(t, "L-1", "5", nil), a.lote(t, "L-2", "8", nil)
	a.contar(t, conteo(tA, "LOT", "9")).errores("lineas[0].loteId")
	a.contar(t, conteo(tA, "SIN", "9", "loteId", l1)).errores("lineas[0].loteId")
	a.contar(t, conteo(tA, "LOT", "9", "loteId", l1), conteo(tA, "LOT", "8", "loteId", l1)).errores("lineas[1].productoId")
	a.contar(t, conteo(tA, "FRA", "1"), conteo(tA, "FRA", "1")).errores("lineas[1].productoId")
	a.contar(t, conteo(tA, "LOT", "1", "loteId", l1, "productoUnidadId", ref(tA, "SIN/UND"))).errores("lineas[0].productoUnidadId")
	comprobar(t, "por lote", a.contar(t, conteo(tA, "LOT", "7", "loteId", l1), conteo(tA, "LOT", "0", "loteId", l2)).movs(), "2→15 -8→7")
	a.sql(t, tA, "UPDATE lotes SET reservado = 3 WHERE id = $1", l1)
	a.sql(t, tA, "UPDATE existencias SET reservado = 3 WHERE producto_id = $1", ref(tA, "LOT"))
	a.contar(t, conteo(tA, "LOT", "2", "loteId", l1)).errores("lineas[0].cantidadContada")
	// Contar un producto sin existencia la crea.
	comprobar(t, "desde cero", a.contar(t, conteo(tA, "FRA", "0.5")).movs(), "0.5→0.5")
	a.cuadrar(t)
}

// Escenario 7 (INV-06, INV-07): un lote nuevo entra con un ingreso con motivo,
// que sube la existencia; con existencias no se quita, primero se retira.
func TestEscenario7_LoteNuevoYDesactivar(t *testing.T) {
	a := nuevaAPI(t)
	r := a.ingresar(t, linea(tA, "LOT/UND", "5", "loteNuevo", obj{"codigo": " sv-lote "}))
	comprobar(t, "ingreso", r.movs(), "5→5")
	lote := r.json()["movimientos"].([]any)[0].(obj)["loteId"].(string)
	comprobar(t, "lote", a.ver(t, verLotes), "sv-lote 5 - o1 activo v1")
	comprobar(t, "fecha de ingreso", a.ver(t, "SELECT (fecha_ingreso = (now() AT TIME ZONE 'America/Lima')::date)::text FROM lotes"), "true")
	a.mover(t, "INGRESO_LIBRE", "", linea(tA, "LOT/UND", "5", "loteNuevo", obj{"codigo": "X"})).errores("motivoCodigo")
	// El código no se repite, sin distinguir mayúsculas, ni en la BD ni en el documento.
	a.ingresar(t, linea(tA, "LOT/UND", "1", "loteNuevo", obj{"codigo": "SV-LOTE"})).errores("lineas[0].loteNuevo.codigo")
	a.ingresar(t, linea(tA, "LOT/UND", "1", "loteNuevo", obj{"codigo": "Ñ"}), linea(tA, "LOT/UND", "1", "loteNuevo", obj{"codigo": "ñ"})).errores("lineas[1].loteNuevo.codigo")

	desactivar := func(id string) resp {
		return a.llamar(t, http.MethodPost, "/lotes/"+id+"/desactivar", a.token(tA), nil)
	}
	desactivar(lote).errores("fisico")
	a.sql(t, tA, "UPDATE lotes SET reservado = 1")
	desactivar(lote).errores("fisico", "reservado")
	a.sql(t, tA, "UPDATE lotes SET reservado = 0")
	a.retirar(t, linea(tA, "LOT/UND", "5", "loteId", lote)).estado(201)
	n := len(a.eventos(t))
	desactivar(lote).estado(204)
	desactivar(lote).estado(204) // idempotente: sin otro evento
	comprobar(t, "evento", a.nombres(t, n), "LoteActualizado")
	comprobar(t, "inactivo", a.ver(t, verLotes), "sv-lote 0 - o1 inactivo v3")
	desactivar(uuid.NewString()).estado(404)

	// Un ingreso, o un conteo que encuentra unidades, lo reactiva (R603).
	a.ingresar(t, linea(tA, "LOT/UND", "2", "loteId", lote)).estado(201)
	comprobar(t, "reactivado", a.ver(t, verLotes), "sv-lote 2 - o1 activo v4")
	a.contar(t, conteo(tA, "LOT", "0", "loteId", lote)).estado(201)
	desactivar(lote).estado(204)
	a.contar(t, conteo(tA, "LOT", "0", "loteId", lote)).estado(201)
	comprobar(t, "contar 0 no lo reactiva", a.ver(t, verLotes), "sv-lote 0 - o1 inactivo v6")
	a.contar(t, conteo(tA, "LOT", "3", "loteId", lote)).estado(201)
	comprobar(t, "reactivado al contar", a.ver(t, verLotes), "sv-lote 3 - o1 activo v7")
	a.cuadrar(t)
}

// H-INV-07: código y vencimiento con If-Match, y orden manual.
func TestLotes_ModificarYOrdenar(t *testing.T) {
	a := nuevaAPI(t)
	l1, l2, l3 := a.lote(t, "L-1", "5", nil), a.lote(t, "L-2", "5", nil), a.lote(t, "L-3", "5", "2099-01-01")
	modificar := func(id, version string, cuerpo obj) resp {
		return a.llamar(t, http.MethodPut, "/lotes/"+id, a.token(tA), cuerpo, "If-Match", fmt.Sprintf("%q", version))
	}
	n := len(a.eventos(t))
	r := modificar(l1, "1", obj{"codigo": "L-1B", "fechaVencimiento": "2098-12-31"}).estado(200)
	if j := r.json(); r.Header().Get("ETag") != `"2"` || j["codigo"] != "L-1B" || j["fechaVencimiento"] != "2098-12-31" || j["fisico"] != "5" || j["version"] != 2.0 {
		t.Errorf("respuesta: %s %v", r.Header().Get("ETag"), j)
	}
	modificar(l1, "1", obj{"codigo": "OTRO"}).estado(412)
	modificar(l1, "2", obj{"codigo": "l-2"}).errores("codigo")
	modificar(l1, "2", obj{"codigo": "L-1B", "fechaVencimiento": "2098-02-30"}).errores("fechaVencimiento")
	modificar(l1, "2", obj{"codigo": "L-1B", "fechaVencimiento": "2098-12-31"}).estado(200) // sin cambios: ni versión ni evento
	modificar(l1, "2", obj{"codigo": "l-1b", "fechaVencimiento": nil}).estado(200)          // el propio código, y sin vencimiento
	modificar(uuid.NewString(), "1", obj{"codigo": "X"}).estado(404)
	comprobar(t, "eventos", a.nombres(t, n), "LoteActualizado LoteActualizado")

	ordenar := func(ids ...string) resp {
		return a.llamar(t, http.MethodPut, "/lotes/orden", a.token(tA), obj{"productoId": ref(tA, "LOT"), "establecimientoId": ref(tA, "EST"), "loteIds": ids})
	}
	n = len(a.eventos(t))
	ordenar(l1, l3).errores("loteIds")
	ordenar(l1, l2, l3, uuid.NewString()).errores("loteIds")
	ordenar(l1, l2, uuid.NewString()).errores("loteIds")
	ordenar(l1, l2, l2).errores("loteIds")
	ordenar().errores("loteIds")
	ordenar(l2, l1, l3).estado(204)
	ordenar(l2, l1, l3).estado(204)
	comprobar(t, "solo los que cambiaron", a.nombres(t, n), "LoteActualizado LoteActualizado")
	comprobar(t, "orden", a.ver(t, verLotes), "l-1b 5 - o2 activo v4 | L-2 5 - o1 activo v1 | L-3 5 2099-01-01 o3 activo v2")
	a.llamar(t, http.MethodPut, "/lotes/orden", a.token(tA), obj{"productoId": ref(tB, "LOT"), "establecimientoId": ref(tB, "EST"), "loteIds": []string{l1}}).
		errores("productoId", "establecimientoId")
	a.llamar(t, http.MethodPut, "/lotes/orden", a.token(tA), obj{"productoId": ref(tA, "LOT"), "establecimientoId": ref(tA, "EST2"), "loteIds": []string{l1}}).
		errores("loteIds")

	// El orden manual manda sobre el vencimiento; un lote nuevo empata con el último (R598).
	a.lote(t, "L-4", "5", "2050-01-01")
	comprobar(t, "según el orden", a.retirar(t, linea(tA, "LOT/UND", "16")).movs(), "-5→15 -5→10 -5→5 -1→4")
	comprobar(t, "tras retirar", a.ver(t, verLotes), "l-1b 0 - o2 activo v5 | L-2 0 - o1 activo v2 | L-3 4 2099-01-01 o3 activo v3 | L-4 0 2050-01-01 o3 activo v2")
	a.cuadrar(t)
}

// H-INV-08: aviso al bajar del mínimo (5), también si pasa directo a AGOTADO (R601).
func TestStockBajoMinimo(t *testing.T) {
	a := nuevaAPI(t)
	for _, p := range []struct {
		paso          string
		contada       string
		avisa, estado string
	}{
		{"de nada a 3", "3", "", "BAJO"}, {"a 10", "10", "", "OK"}, {"a 6", "6", "", "OK"}, {"a 5", "5", "StockBajoMinimo", "BAJO"},
		{"a 4", "4", "", "BAJO"}, {"a 0", "0", "", "AGOTADO"}, {"a 20", "20", "", "OK"}, {"directo a 0", "0", "StockBajoMinimo", "AGOTADO"},
	} {
		n := len(a.eventos(t))
		a.contar(t, conteo(tA, "SIN", p.contada)).estado(201)
		comprobar(t, p.paso, a.nombres(t, n), strings.TrimSpace("MovimientoInventarioRegistrado StockActualizado "+p.avisa))
		if e := a.eventos(t)[n+1].data["estado"]; e != p.estado {
			t.Errorf("%s: estado %v, se esperaba %s", p.paso, e, p.estado)
		}
	}
	// Sin mínimo no hay aviso.
	a.ingresar(t, linea(tA, "FRA/UND", "1")).estado(201)
	n := len(a.eventos(t))
	a.retirar(t, linea(tA, "FRA/UND", "1")).estado(201)
	comprobar(t, "sin mínimo", a.nombres(t, n), "MovimientoInventarioRegistrado StockActualizado")
}

// H-INV-09: apagado, todo comando da 409; INICIALIZANDO los admite y es el
// único estado con conteo inicial (R602).
func TestComandos_EstadoDelModulo(t *testing.T) {
	a := nuevaAPI(t)
	l := a.lote(t, "L-1", "5", nil)
	inicial := func() resp {
		return a.alta(t, tA, "/ajustes", obj{"establecimientoId": ref(tA, "EST"), "inicial": true, "motivoCodigo": "CONTEO", "lineas": []obj{conteo(tA, "SIN", "4")}})
	}
	inicial().errores("inicial")
	modulo := func(on bool, version int) {
		t.Helper()
		if err := a.aplicar(t, tA, natsapi.TipoModulos, obj{"modulos": obj{"inventario": on, "facturacionElectronica": true, "version": version}, "requiereAjusteInicial": on}); err != nil {
			t.Fatal(err)
		}
	}
	modulo(false, 2)
	antes := a.ver(t, verExistencias) + a.ver(t, verLotes)
	for i, r := range []resp{
		a.ingresar(t, linea(tA, "SIN/UND", "1")), a.contar(t, conteo(tA, "SIN", "1")), inicial(),
		a.llamar(t, http.MethodPut, "/lotes/"+l, a.token(tA), obj{"codigo": "X"}, "If-Match", `"1"`),
		a.llamar(t, http.MethodPut, "/lotes/orden", a.token(tA), obj{"productoId": ref(tA, "LOT"), "establecimientoId": ref(tA, "EST"), "loteIds": []string{l}}),
		a.llamar(t, http.MethodPost, "/lotes/"+l+"/desactivar", a.token(tA), nil),
	} {
		if r.Code != http.StatusConflict || !strings.Contains(r.Body.String(), "desactivado") {
			t.Errorf("comando %d con el módulo apagado: %d %s", i, r.Code, r.Body)
		}
	}
	comprobar(t, "congelado", a.ver(t, verExistencias)+a.ver(t, verLotes), antes)
	modulo(true, 3)
	if d := inicial().estado(201).json(); d["esConteoInicial"] != true || d["tipo"] != "AJUSTE" {
		t.Errorf("conteo inicial: %v", d)
	}
	a.ingresar(t, linea(tA, "SIN/UND", "1")).estado(201)
	a.cuadrar(t)
}

// Otra empresa ni ve ni toca los lotes; un reintento no se aplica dos veces.
func TestComandos_TenantEIdempotencia(t *testing.T) {
	a := nuevaAPI(t)
	l := a.lote(t, "L-1", "5", nil)
	a.llamar(t, http.MethodPut, "/lotes/"+l, a.token(tB), obj{"codigo": "X"}, "If-Match", `"1"`).estado(404)
	a.llamar(t, http.MethodPost, "/lotes/"+l+"/desactivar", a.token(tB), nil).estado(404)
	a.alta(t, tB, "/movimientos", obj{"tipo": "RETIRO", "establecimientoId": ref(tB, "EST"), "motivoCodigo": "MERMA",
		"lineas": []obj{linea(tB, "LOT/UND", "1", "loteId", l)}}).errores("lineas[0].loteId")
	comprobar(t, "B no tiene nada", a.texto(t, tB, verExistencias), "")

	cuerpo := obj{"tipo": "RETIRO", "establecimientoId": ref(tA, "EST"), "motivoCodigo": "MERMA", "lineas": []obj{linea(tA, "LOT/UND", "1")}}
	pedir := func() resp {
		return a.llamar(t, http.MethodPost, "/movimientos", a.token(tA), cuerpo, "Idempotency-Key", "k-1").estado(201)
	}
	if r1, r2 := pedir(), pedir(); r1.Body.String() != r2.Body.String() || r2.Header().Get("Idempotent-Replayed") != "true" {
		t.Errorf("la repetición no devuelve la original:\n%s\n%s", r1.Body, r2.Body)
	}
	a.llamar(t, http.MethodPost, "/movimientos", a.token(tA), cuerpo).estado(400) // sin clave
	comprobar(t, "una sola vez", a.ver(t, verExistencias), "LOT 4/0 - v2")
	a.cuadrar(t)
}

// INV-R2 e INV-NF3: salidas simultáneas no dejan negativos ni deadlocks, y el
// kardex queda en el mismo orden que sus saldos.
func TestConcurrencia(t *testing.T) {
	a := nuevaAPI(t)
	enParalelo := func(n int, fn func(i int) resp) map[int]int {
		var wg sync.WaitGroup
		var mu sync.Mutex
		estados := map[int]int{}
		for i := range n {
			wg.Go(func() {
				r := fn(i)
				mu.Lock()
				defer mu.Unlock()
				if estados[r.Code]++; r.Code >= 500 {
					t.Errorf("%d: %s", r.Code, r.Body)
				}
			})
		}
		wg.Wait()
		return estados
	}
	// Primer ingreso simultáneo de productos sin existencia, con las líneas en orden inverso.
	par := func(i int, sin, fra obj) []obj {
		if i%2 == 0 {
			return []obj{sin, fra}
		}
		return []obj{fra, sin}
	}
	if e := enParalelo(20, func(i int) resp {
		return a.ingresar(t, par(i, linea(tA, "SIN/UND", "1", "costoUnitario", "2"), linea(tA, "FRA/UND", "1"))...)
	}); e[201] != 20 {
		t.Fatalf("ingresos: %v", e)
	}
	comprobar(t, "ingresos", a.ver(t, verExistencias), "FRA 20/0 - v20 | SIN 20/0 @2 v20")
	// 50 retiros de 1 sobre 20.
	if e := enParalelo(50, func(i int) resp {
		return a.retirar(t, par(i, linea(tA, "SIN/UND", "1"), linea(tA, "FRA/UND", "1"))...)
	}); e[201] != 20 || e[422] != 30 {
		t.Fatalf("retiros: %v", e)
	}
	comprobar(t, "retiros", a.ver(t, verExistencias), "FRA 0/0 - v40 | SIN 0/0 @2 v40")
	// Lotes: retiros automáticos mientras se reordena y se ingresa.
	l1, l2 := a.lote(t, "L-1", "10", nil), a.lote(t, "L-2", "10", "2099-01-01")
	enParalelo(40, func(i int) resp {
		switch i % 4 {
		case 0:
			ids := []string{l1, l2}
			if i%8 == 0 {
				ids = []string{l2, l1}
			}
			return a.llamar(t, http.MethodPut, "/lotes/orden", a.token(tA), obj{"productoId": ref(tA, "LOT"), "establecimientoId": ref(tA, "EST"), "loteIds": ids})
		case 1:
			return a.ingresar(t, linea(tA, "LOT/UND", "1", "loteId", l2), linea(tA, "LOT/UND", "1", "loteId", l1))
		}
		return a.retirar(t, linea(tA, "LOT/UND", "3"))
	})
	a.cuadrar(t)
	// Saldo de cada movimiento = saldo anterior + cantidad, en el orden de registro.
	comprobar(t, "saldos encadenados", a.ver(t, `SELECT id::text FROM (SELECT id, saldo_base, cantidad_base,
		COALESCE(lag(saldo_base) OVER (PARTITION BY producto_id, establecimiento_id ORDER BY registrado_en, id), 0) AS anterior FROM movimientos) s
		WHERE saldo_base <> anterior + cantidad_base`), "")
}

// INV-NF3: un deadlock o un conflicto de serialización repite la transacción
// entera, con un tope; otro error, no.
func TestEnTx_Reintenta(t *testing.T) {
	e := nuevoEntorno(t)
	repo := pg.NuevoRepositorio(e.app)
	for _, c := range []struct {
		codigo           string
		fallas, intentos int
		falla            bool
	}{{"40P01", 2, 3, false}, {"40001", 3, 4, false}, {"40P01", 9, 4, true}, {"23505", 1, 1, true}} {
		n := 0
		err := repo.EnTx(tenant.With(t.Context(), tA), func(tx aplicacion.Tx) error {
			if n++; n <= c.fallas {
				return &pgconn.PgError{Code: c.codigo}
			}
			_, err := tx.Ahora(t.Context())
			return err
		})
		var pe *pgconn.PgError
		if n != c.intentos || (err != nil) != c.falla || (c.falla && (!errors.As(err, &pe) || pe.Code != c.codigo)) {
			t.Errorf("%s ×%d: %d intentos, err=%v", c.codigo, c.fallas, n, err)
		}
	}
}

// El documento más grande que admite el contrato, y el tope de movimientos
// (un evento debe caber en un mensaje de NATS).
func TestMovimientos_DocumentoMaximo(t *testing.T) {
	a := nuevaAPI(t)
	for d := range 4 {
		var ls []obj
		for i := range 500 {
			if d == 3 && i > 0 {
				break
			}
			ls = append(ls, linea(tA, "LOT/UND", "1", "loteNuevo", obj{"codigo": fmt.Sprintf("L-%d-%d", d, i)}))
		}
		if a.ingresar(t, ls...).estado(201); len(ls) == 500 {
			a.ingresar(t, append(ls, ls[0])...).errores("lineas")
		}
	}
	a.retirar(t, linea(tA, "LOT/UND", "1501")).errores("lineas")
	if n := len(a.retirar(t, linea(tA, "LOT/UND", "1500")).estado(201).json()["movimientos"].([]any)); n != 1500 {
		t.Errorf("%d movimientos", n)
	}
	comprobar(t, "saldo", a.ver(t, verExistencias), "LOT 1/0 - v5")
	a.cuadrar(t)
}
