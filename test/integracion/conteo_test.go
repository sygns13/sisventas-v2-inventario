// Módulo apagado y conteo inicial (07-inventario T7; H-INV-09, ADR-014, R616):
// encendido → apagado → encendido, con las ventas y compras que se omiten.
package integracion_test

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	natsapi "github.com/sygns13/sisventas-v2-inventario/internal/adaptadores/nats"
)

// modulo publica ModulosEmpresaActualizados, como Organización: al encender
// pide el ajuste inicial.
func (a *api) modulo(t *testing.T, on bool, version int) {
	t.Helper()
	if err := a.aplicar(t, tA, natsapi.TipoModulos, obj{"modulos": obj{"inventario": on, "facturacionElectronica": true, "version": version}, "requiereAjusteInicial": on}); err != nil {
		t.Fatal(err)
	}
}

// inicial cuenta en EST con la marca del conteo inicial.
func (a *api) inicial(t *testing.T, lineas ...obj) resp {
	return a.alta(t, tA, "/ajustes", obj{"establecimientoId": ref(tA, "EST"), "inicial": true, "motivoCodigo": "CONTEO", "lineas": lineas})
}

func (a *api) cerrar(t *testing.T, est string, cuerpo any) resp {
	return a.llamar(t, http.MethodPost, "/conteo-inicial/"+ref(tA, est)+"/cerrar", a.token(tA), cuerpo)
}

var aceptar = obj{"aceptarAvisos": true}

// nombreDe el establecimiento o producto de prueba con ese id.
func nombreDe(id any) string {
	for _, n := range []string{"EST", "EST2", "CERRADO", "SIN", "LOT", "FRA"} {
		if ref(tA, n) == id {
			return n
		}
	}
	return fmt.Sprint(id)
}

// conteoRes resume un 200: "INICIALIZANDO EST2".
func (r resp) conteoRes() string {
	r.t.Helper()
	j := r.estado(http.StatusOK).json()
	out := []string{j["estado"].(string)}
	for _, id := range j["pendientes"].([]any) {
		out = append(out, nombreDe(id))
	}
	return strings.Join(out, " ")
}

// avisos resume un 409 con avisos, ordenados: "EST/SIN SIN_CONTAR".
func (r resp) avisos() string {
	r.t.Helper()
	j := r.estado(http.StatusConflict).json()
	as, ok := j["avisos"].([]any)
	if !ok || int(j["totalAvisos"].(float64)) != len(as) {
		r.t.Fatalf("409 sin avisos o con otro total: %s", r.Body)
	}
	var out []string
	for _, x := range as {
		x := x.(obj)
		out = append(out, fmt.Sprintf("%s/%s %s", nombreDe(x["establecimientoId"]), nombreDe(x["productoId"]), x["motivo"]))
	}
	slices.Sort(out)
	return strings.Join(out, " | ")
}

func (a *api) sinAvisosNiCierre(t *testing.T, r resp, detalle string) {
	t.Helper()
	if j := r.estado(http.StatusConflict).json(); j["avisos"] != nil || !strings.Contains(fmt.Sprint(j["detail"]), detalle) {
		t.Errorf("409: %s, se esperaba %q", r.Body, detalle)
	}
}

// El ciclo completo: apagado no se toca el stock; al reactivar, INICIALIZANDO
// hasta cerrar todos los conteos; después las reservas funcionan.
func TestConteo_CicloCompleto(t *testing.T) {
	a := nuevaAPI(t)
	a.ingresar(t, linea(tA, "SIN/UND", "24")).estado(201)
	l1 := a.lote(t, "L-1", "10", nil)
	l := lineaVenta("1", "SIN/CJ", 1)
	a.sinAvisosNiCierre(t, a.cerrar(t, "EST", nil), "no está en conteo inicial")

	// Apagado: congelado, y se publica el estado.
	n := len(a.eventos(t))
	a.modulo(t, false, 2)
	antes := a.ver(t, verExistencias) + a.ver(t, verLotes)
	v := nuevaVenta()
	comprobar(t, "venta apagado", a.reservar(t, v, l)+a.confirmar(t, v, l)+a.anular(t, v), "")
	comprobar(t, "compra apagado", a.comprar(t, nuevaRecepcion(), lineaCompra("1", "SIN/UND", 10, "2")), "")
	comprobar(t, "congelado", a.ver(t, verExistencias)+a.ver(t, verLotes), antes)
	a.sinAvisosNiCierre(t, a.cerrar(t, "EST", nil), "desactivado")

	// Reactivado: cuenta y cierra establecimiento por establecimiento.
	a.modulo(t, true, 3)
	v = nuevaVenta()
	comprobar(t, "venta en INICIALIZANDO", a.reservar(t, v, l)+a.confirmar(t, v, l), "")
	comprobar(t, "sin contar", a.cerrar(t, "EST", nil).avisos(), "EST/LOT SIN_CONTAR | EST/SIN SIN_CONTAR")
	comprobar(t, "conteo", a.inicial(t, conteo(tA, "SIN", "15"), conteo(tA, "LOT", "10", "loteId", l1)).movs(), "-9→15")
	comprobar(t, "cierra EST", a.cerrar(t, "EST", nil).conteoRes(), "INICIALIZANDO EST2")
	comprobar(t, "otra vez", a.cerrar(t, "EST", nil).conteoRes(), "INICIALIZANDO EST2")
	comprobar(t, "todavía se omite", a.reservar(t, nuevaVenta(), l), "")
	comprobar(t, "cierra EST2", a.cerrar(t, "EST2", nil).conteoRes(), "ACTIVO")
	comprobar(t, "estado", a.ver(t, verEstado), "ACTIVO/true/4/3")
	a.sinAvisosNiCierre(t, a.cerrar(t, "EST2", nil), "no está en conteo inicial")

	var estados []string
	for _, e := range a.eventos(t)[n:] {
		if strings.Contains(e.tipo, "EstadoInventarioActualizado") {
			if e.agregado != tA.String() || e.data["version"] != float64(e.version) {
				t.Errorf("estado publicado: %+v", e)
			}
			estados = append(estados, fmt.Sprint(e.data["estado"], e.version))
		}
	}
	comprobar(t, "estados publicados", strings.Join(estados, " "), "APAGADO2 INICIALIZANDO3 ACTIVO4")

	v = nuevaVenta()
	comprobar(t, "reserva", a.reservar(t, v, l), "StockReservado StockActualizado StockBajoMinimo")
	comprobar(t, "confirma", a.confirmar(t, v, l), "StockDescontado MovimientoInventarioRegistrado StockActualizado")
	comprobar(t, "stock", a.ver(t, verStock), "LOT 10/0 | SIN 3/0")
	a.cuadrarVentas(t)

	// Un segundo ciclo empieza de cero: nada está contado ni cerrado.
	a.modulo(t, false, 4)
	a.modulo(t, true, 5)
	comprobar(t, "segundo ciclo", a.cerrar(t, "EST", nil).avisos(), "EST/LOT SIN_CONTAR | EST/SIN SIN_CONTAR")
	comprobar(t, "aceptando", a.cerrar(t, "EST", aceptar).conteoRes(), "INICIALIZANDO EST2")
	comprobar(t, "congelado se conserva", a.ver(t, verStock), "LOT 10/0 | SIN 3/0")
}

// R616: lo que se movió después de contarlo se avisa, también si el
// establecimiento ya estaba cerrado; al recontar deja de avisarse.
func TestConteo_AvisaLoMovidoTrasContar(t *testing.T) {
	a := nuevaAPI(t)
	a.ingresar(t, linea(tA, "SIN/UND", "24"), linea(tA, "FRA/UND", "5")).estado(201)
	l1, l2 := a.lote(t, "L-1", "10", nil), a.lote(t, "L-2", "4", nil)
	deAntes, apagada := nuevaVenta(), nuevaVenta()
	venta := lineaVenta("1", "SIN/UND", 1)
	a.reservar(t, deAntes, venta)
	a.confirmar(t, deAntes, venta)
	a.modulo(t, false, 2)
	a.confirmar(t, apagada, lineaVenta("1", "LOT/UND", 1))
	a.modulo(t, true, 3)

	contarTodo := func() {
		t.Helper()
		a.inicial(t, conteo(tA, "SIN", "20"), conteo(tA, "FRA", "0"), conteo(tA, "LOT", "10", "loteId", l1), conteo(tA, "LOT", "4", "loteId", l2)).estado(201)
	}
	// Lo de antes de contar no se avisa; una reserva o un intento, tampoco.
	a.confirmar(t, nuevaVenta(), venta)
	contarTodo()
	a.reservar(t, nuevaVenta(), venta)
	comprobar(t, "cierra EST", a.cerrar(t, "EST", nil).conteoRes(), "INICIALIZANDO EST2")

	r := nuevaRecepcion()
	for _, c := range []struct {
		paso   string
		mover  func()
		avisos string
	}{
		{"venta", func() { a.confirmar(t, nuevaVenta(), venta) }, "EST/SIN MOVIDO_TRAS_CONTEO"},
		{"venta de lo contado en 0", func() { a.confirmar(t, nuevaVenta(), lineaVenta("1", "FRA/UND", 1)) }, "EST/FRA MOVIDO_TRAS_CONTEO"},
		{"anulación de una venta descontada", func() { a.anular(t, deAntes) }, "EST/SIN MOVIDO_TRAS_CONTEO"},
		{"anulación de una venta omitida", func() { a.anular(t, apagada) }, "EST/LOT MOVIDO_TRAS_CONTEO"},
		{"anulación de una venta desconocida", func() { a.anular(t, nuevaVenta()) }, ""},
		{"compra y su reversión", func() {
			a.comprar(t, r, lineaCompra("1", "SIN/UND", 1, "2"))
			a.revertir(t, r, lineaCompra("1", "SIN/UND", 1, "2"))
		}, "EST/SIN MOVIDO_TRAS_CONTEO"},
	} {
		c.mover()
		// EST ya cerró: lo avisa el último cierre, que no se aplica.
		if c.avisos != "" {
			comprobar(t, c.paso, a.cerrar(t, "EST2", nil).avisos(), c.avisos)
			comprobar(t, c.paso+": sigue pendiente", a.cerrar(t, "EST", nil).conteoRes(), "INICIALIZANDO EST2")
		}
		contarTodo()
	}

	// Con varios lotes vale el que se contó antes: recontar uno no basta.
	a.confirmar(t, nuevaVenta(), lineaVenta("1", "LOT/UND", 1))
	a.inicial(t, conteo(tA, "LOT", "9", "loteId", l1)).estado(201)
	comprobar(t, "un lote", a.cerrar(t, "EST2", nil).avisos(), "EST/LOT MOVIDO_TRAS_CONTEO")
	a.inicial(t, conteo(tA, "LOT", "4", "loteId", l2)).estado(201)
	comprobar(t, "recontado", a.cerrar(t, "EST2", nil).conteoRes(), "ACTIVO")
	a.cuadrarVentas(t)
}

// Una empresa nueva carga su stock con un ingreso STOCK_INICIAL: vale como
// conteo solo donde no había nada.
func TestConteo_StockInicial(t *testing.T) {
	a := nuevaAPI(t)
	a.ingresar(t, linea(tA, "SIN/UND", "5")).estado(201)
	a.modulo(t, false, 2)
	a.modulo(t, true, 3)
	a.lote(t, "L-1", "10", nil)
	a.ingresar(t, linea(tA, "FRA/UND", "2"), linea(tA, "FRA/UND", "3"), linea(tA, "SIN/UND", "1")).estado(201)
	comprobar(t, "stock previo", a.cerrar(t, "EST", nil).avisos(), "EST/SIN SIN_CONTAR")
	a.mover(t, "INGRESO_LIBRE", "DEVOLUCION", linea(tA, "LOT/UND", "1", "loteNuevo", obj{"codigo": "L-2"})).estado(201)
	comprobar(t, "otro motivo", a.cerrar(t, "EST", nil).avisos(), "EST/LOT SIN_CONTAR | EST/SIN SIN_CONTAR")
	// Lo que se cargó y luego se vendió también se avisa.
	a.confirmar(t, nuevaVenta(), lineaVenta("1", "FRA/UND", 1))
	comprobar(t, "vendido tras cargar", a.cerrar(t, "EST", nil).avisos(), "EST/FRA MOVIDO_TRAS_CONTEO | EST/LOT SIN_CONTAR | EST/SIN SIN_CONTAR")
	a.cuadrar(t)
}

// Solo cuentan los establecimientos activos; si el que faltaba se desactiva,
// repetir el cierre de otro activa el inventario.
func TestConteo_Establecimientos(t *testing.T) {
	a := nuevaAPI(t)
	a.modulo(t, false, 2)
	a.modulo(t, true, 3)
	if r := a.cerrar(t, "CERRADO", nil); !strings.Contains(r.errores("establecimientoId"), "inactivo") {
		t.Errorf("inactivo: %s", r.Body)
	}
	a.cerrar(t, "NO-EXISTE", nil).estado(http.StatusNotFound)
	a.llamar(t, http.MethodPost, "/conteo-inicial/"+ref(tA, "EST")+"/cerrar", a.token(tB), nil).estado(http.StatusConflict)
	comprobar(t, "cierra EST", a.cerrar(t, "EST", nil).conteoRes(), "INICIALIZANDO EST2")
	a.sql(t, tA, `UPDATE r_establecimientos SET activo = false WHERE id = $1`, ref(tA, "EST2"))
	comprobar(t, "no activa solo", a.ver(t, verEstado), "INICIALIZANDO/true/3/3")
	comprobar(t, "se repite", a.cerrar(t, "EST", nil).conteoRes(), "ACTIVO")
	comprobar(t, "quién cerró", a.ver(t, `SELECT cerrado_por FROM conteo_inicial`), "sub-almacenero")
}

// Con más avisos que el máximo se devuelven 500 y el total.
func TestConteo_MuchosAvisos(t *testing.T) {
	a := nuevaAPI(t)
	a.modulo(t, false, 2)
	a.modulo(t, true, 3)
	a.sql(t, tA, `INSERT INTO existencias (tenant_id, producto_id, establecimiento_id, fisico) SELECT '{T}', gen_random_uuid(), $1, 1 FROM generate_series(1, 620)`, ref(tA, "EST"))
	j := a.cerrar(t, "EST", nil).estado(http.StatusConflict).json()
	if n := len(j["avisos"].([]any)); n != 500 || j["totalAvisos"] != float64(620) {
		t.Errorf("%d avisos de %v", n, j["totalAvisos"])
	}
}

// Una venta que se está omitiendo mientras se cierra no se pierde: el cierre la
// espera y la avisa. Y al revés: si el cierre va primero, la venta se descuenta.
func TestConteo_VentaDuranteElCierre(t *testing.T) {
	a := nuevaAPI(t)
	a.ingresar(t, linea(tA, "SIN/UND", "10")).estado(201)
	a.modulo(t, false, 2)
	a.modulo(t, true, 3)
	a.inicial(t, conteo(tA, "SIN", "10")).estado(201)
	a.cerrar(t, "EST2", nil).estado(200)
	esperando := func() bool {
		return a.ver(t, `SELECT count(*)::text FROM pg_stat_activity WHERE datname = current_database() AND wait_event_type = 'Lock'`) != "0"
	}
	esperar := func(que string) {
		t.Helper()
		for lim := time.Now().Add(10 * time.Second); !esperando(); time.Sleep(10 * time.Millisecond) {
			if time.Now().After(lim) {
				t.Fatalf("no espera: %s", que)
			}
		}
	}
	var wg sync.WaitGroup
	defer wg.Wait()

	// La venta ya leyó INICIALIZANDO y aún no confirma su transacción.
	var cierre resp
	if err := a.enTenant(t.Context(), tA, func(tx pgx.Tx) error {
		if _, err := tx.Exec(t.Context(), `SELECT estado FROM estado_tenant FOR SHARE`); err != nil {
			return err
		}
		wg.Go(func() { cierre = a.cerrar(t, "EST", nil) })
		esperar("el cierre a la venta")
		_, err := tx.Exec(t.Context(), sql(tA, `INSERT INTO eventos_omitidos (event_id, tenant_id, tipo, recibido_en, referencia_id, establecimiento_id, productos)
			VALUES (gen_random_uuid(), '{T}', 'x', clock_timestamp(), gen_random_uuid(), $1, ARRAY[$2::uuid])`), ref(tA, "EST"), ref(tA, "SIN"))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	wg.Wait()
	comprobar(t, "la avisa", cierre.avisos(), "EST/SIN MOVIDO_TRAS_CONTEO")

	// El cierre va primero: la venta espera, ve ACTIVO y descuenta.
	var err2 error
	if err := a.enTenant(t.Context(), tA, func(tx pgx.Tx) error {
		if _, err := tx.Exec(t.Context(), `UPDATE estado_tenant SET estado = 'ACTIVO', version = version + 1`); err != nil {
			return err
		}
		wg.Go(func() {
			err2 = a.recibir(t.Context(), a.app, natsapi.TipoVentaConfirmada, nuevaVenta(), con(datosVenta([]obj{lineaVenta("1", "SIN/UND", 4)}), comprobante(1)))
		})
		esperar("la venta al cierre")
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	wg.Wait()
	if err2 != nil {
		t.Fatal(err2)
	}
	comprobar(t, "descontada", a.ver(t, verStock), "SIN 6/0")
	a.cuadrarVentas(t)
}

// Dos usuarios cierran a la vez el último establecimiento de cada uno: uno de
// los dos activa, y el estado se publica una sola vez.
func TestConteo_CierresSimultaneos(t *testing.T) {
	a := nuevaAPI(t)
	for i := range 5 {
		a.modulo(t, false, 2+2*i)
		a.modulo(t, true, 3+2*i)
		antes := a.contarEventos(t)["EstadoInventarioActualizado"]
		var wg sync.WaitGroup
		rs := make([]resp, 2)
		for j, est := range []string{"EST", "EST2"} {
			wg.Go(func() { rs[j] = a.cerrar(t, est, nil) })
		}
		wg.Wait()
		estados := []string{rs[0].conteoRes(), rs[1].conteoRes()}
		slices.Sort(estados)
		if estados[0] != "ACTIVO" || !strings.HasPrefix(estados[1], "INICIALIZANDO EST") {
			t.Errorf("ronda %d: %v", i, estados)
		}
		if n := a.contarEventos(t)["EstadoInventarioActualizado"] - antes; n != 1 {
			t.Errorf("ronda %d: %d eventos de estado", i, n)
		}
	}
}

// El ciclo por NATS, con el consumidor real de Organización: un evento
// repetido no reinicia el conteo ni publica otra vez.
func TestConteo_NATS(t *testing.T) {
	a := nuevaAPI(t)
	b := nuevoBus(t, a.entorno, "organizacion")
	b.consumir(func(ctx context.Context) error { return natsapi.ConsumirOrganizacion(ctx, b.jsCons, a.app) })
	ev := ejemplo(t, "organizacion/ejemplos/ModulosEmpresaActualizados") // v3, reactivación
	ev.ID, ev.TenantID, ev.Subject = uuid.Must(uuid.NewV7()), tA, tA
	n := len(a.eventos(t))
	b.publicar(ev)
	b.procesado(ev)
	comprobar(t, "reactivado", a.ver(t, verEstado), "INICIALIZANDO/true/2/3")
	comprobar(t, "cierra EST", a.cerrar(t, "EST", nil).conteoRes(), "INICIALIZANDO EST2")
	otro := ev
	otro.ID = uuid.Must(uuid.NewV7())
	b.publicar(ev)
	b.publicar(otro)
	b.procesado(otro)
	comprobar(t, "no reinicia", a.cerrar(t, "EST2", nil).conteoRes(), "ACTIVO")
	comprobar(t, "publicados", a.nombres(t, n), "EstadoInventarioActualizado EstadoInventarioActualizado")
}
