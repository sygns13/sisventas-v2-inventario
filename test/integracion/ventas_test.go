// Saga de venta (07-inventario T4; H-INV-01, H-INV-02, ADR-011): reserva,
// confirmación, expiración y reingreso, con un productor falso de los eventos
// de Ventas.
package integracion_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.opentelemetry.io/otel"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"

	"github.com/sygns13/sisventas-v2-libs-go/datos"
	"github.com/sygns13/sisventas-v2-libs-go/eventos"
	"github.com/sygns13/sisventas-v2-libs-go/tenant"
	"github.com/sygns13/sisventas-v2-libs-go/testkit"

	natsapi "github.com/sygns13/sisventas-v2-inventario/internal/adaptadores/nats"
	"github.com/sygns13/sisventas-v2-inventario/internal/adaptadores/pg"
	"github.com/sygns13/sisventas-v2-inventario/internal/aplicacion"
	"github.com/sygns13/sisventas-v2-inventario/internal/contratos"
	"github.com/sygns13/sisventas-v2-inventario/internal/expiracion"
)

// lineaVenta: lo que Ventas publica por línea, en la unidad "SIN/CJ".
func lineaVenta(id, unidad string, cantidad int) obj {
	p, u, _ := strings.Cut(unidad, "/")
	factor := map[string]int{"UND": 1, "CJ": 12}[u]
	return obj{"lineaId": id, "productoId": ref(tA, p), "unidadId": ref(tA, unidad), "cantidad": strconv.Itoa(cantidad),
		"factor": strconv.Itoa(factor), "cantidadBase": strconv.Itoa(cantidad * factor)}
}

// recibir aplica un evento de Ventas como lo hace el consumidor: una
// transacción del tenant. Sin t.Fatal: se usa desde otras goroutines.
func (a *api) recibir(ctx context.Context, pool *pgxpool.Pool, tipo string, venta uuid.UUID, d obj) error {
	return aplicarEvento(ctx, pool, a.ventas, tipo, venta, 1, con(obj{"ventaId": venta}, d))
}

func aplicarEvento(ctx context.Context, pool *pgxpool.Pool, fn eventos.Handler, tipo string, agregado uuid.UUID, version int64, d obj) error {
	ev, err := eventos.Nuevo(tipo, agregado, version, d)
	if err != nil {
		return err
	}
	ev.ID, ev.TenantID = uuid.Must(uuid.NewV7()), tA
	ctx = tenant.With(ctx, tA)
	return datos.InTenantTx(ctx, pool, func(tx pgx.Tx) error { return fn(ctx, tx, ev) })
}

// contarEventos del outbox por nombre.
func (a *api) contarEventos(t *testing.T) map[string]int {
	t.Helper()
	filas, err := a.relay.Query(t.Context(), `SELECT split_part(tipo, '.', 4), count(*) FROM outbox GROUP BY 1`)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]int{}
	var nombre string
	var n int
	if _, err := pgx.ForEachRow(filas, []any{&nombre, &n}, func() error { out[nombre] = n; return nil }); err != nil {
		t.Fatal(err)
	}
	return out
}

// INV-NF2: 50 ventas simultáneas de un producto con stock 10 → exactamente 10
// unidades reservadas, 40 rechazos y ningún negativo. Se repite (100 rondas;
// SV_CARRERA_RONDAS la cambia), alternando productos sin y con lotes.
func TestINVNF2_Carrera(t *testing.T) {
	a := montarAPI(t)
	const ventas, stock = 50, 10
	rondas := 100
	if v, err := strconv.Atoi(os.Getenv("SV_CARRERA_RONDAS")); err == nil {
		rondas = v
	}
	pool := testkit.Pool(t, a.bd.App+"&pool_max_conns="+strconv.Itoa(ventas))
	for r := range rondas {
		p := fmt.Sprintf("NF2-%d", r)
		conLotes := r%2 == 1
		a.producto(t, p, conLotes)
		if conLotes {
			for i, n := range []string{"4", "6"} {
				a.ingresar(t, linea(tA, p+"/UND", n, "loteNuevo", obj{"codigo": fmt.Sprint("L-", i)})).estado(201)
			}
		} else {
			a.ingresar(t, linea(tA, p+"/UND", strconv.Itoa(stock))).estado(201)
		}
		antes := a.contarEventos(t)

		var wg sync.WaitGroup
		salida := make(chan struct{})
		errs := make([]error, ventas)
		for i := range ventas {
			wg.Go(func() {
				<-salida
				errs[i] = a.recibir(t.Context(), pool, natsapi.TipoVentaPorConfirmar, uuid.Must(uuid.NewV7()),
					obj{"establecimientoId": ref(tA, "EST"), "lineas": []obj{lineaVenta("1", p+"/UND", 1)}})
			})
		}
		close(salida)
		wg.Wait()

		for i, err := range errs {
			if err != nil {
				t.Errorf("ronda %d, venta %d: %v", r, i, err)
			}
		}
		despues := a.contarEventos(t)
		reservadas, rechazadas := despues["StockReservado"]-antes["StockReservado"], despues["StockInsuficiente"]-antes["StockInsuficiente"]
		saldo := a.ver(t, `SELECT trim_scale(fisico)::text || '/' || trim_scale(reservado)::text FROM existencias WHERE producto_id = '`+ref(tA, p)+`'`)
		if reservadas != stock || rechazadas != ventas-stock || saldo != "10/10" {
			t.Fatalf("ronda %d: %d ventas reservadas y %d rechazadas, físico/reservado %s; se esperaban %d, %d y 10/10",
				r, reservadas, rechazadas, saldo, stock, ventas-stock)
		}
		if conLotes {
			comprobar(t, "reservado de los lotes", a.ver(t, `SELECT trim_scale(sum(reservado))::text FROM lotes WHERE producto_id = '`+ref(tA, p)+`'`), "10")
		}
	}
	a.cuadrarVentas(t)
}

// producto agrega a la réplica del tenant A un producto con una sola unidad.
func (a *api) producto(t *testing.T, nombre string, lotes bool) {
	t.Helper()
	a.sql(t, tA, `INSERT INTO r_productos (tenant_id, id, codigo, nombre, controla_lotes, categoria_id, activo, version)
	              VALUES ('{T}', $1, $2, $2, $3, '{CAT}', true, 1)`, ref(tA, nombre), nombre, lotes)
	a.sql(t, tA, `INSERT INTO r_producto_unidades (tenant_id, id, producto_id, nombre, abreviatura, codigo_sunat, factor, es_base, activo)
	              VALUES ('{T}', $1, $2, 'Unidad', 'UND', 'NIU', 1, true, true)`, ref(tA, nombre+"/UND"), ref(tA, nombre))
}

const (
	verReservas = `SELECT concat_ws(' ', r.estado, r.motivo_liberacion, (SELECT string_agg(l.linea_id || ':' || COALESCE(o.codigo, '-') || '×' || trim_scale(l.cantidad_base), ',' ORDER BY l.linea_id, o.codigo)
	                 FROM reserva_lineas l LEFT JOIN lotes o ON o.id = l.lote_id WHERE l.reserva_id = r.id)) FROM reservas r`
	verStock      = `SELECT concat_ws(' ', p.codigo, trim_scale(e.fisico)::text || '/' || trim_scale(e.reservado)::text) FROM existencias e JOIN r_productos p ON p.id = e.producto_id`
	verStockLotes = `SELECT codigo || ' ' || trim_scale(fisico)::text || '/' || trim_scale(reservado)::text || CASE WHEN activo THEN '' ELSE ' inactivo' END FROM lotes`
	// Kardex de las ventas: movimiento, producto, lote, cantidad→saldo@costo, cantidad de origen, comprobante.
	verKardexVentas = `SELECT concat_ws(' ', m.tipo, p.codigo, l.codigo, trim_scale(m.cantidad_base) || '→' || trim_scale(m.saldo_base) || COALESCE('@' || trim_scale(m.costo_unitario), ''),
	                     trim_scale(m.cantidad_origen) || 'x' || trim_scale(m.factor), d.referencia_numero || COALESCE('/' || d.creado_por, ''))
	                     FROM movimientos m JOIN documentos_movimiento d ON d.id = m.documento_id JOIN r_productos p ON p.id = m.producto_id LEFT JOIN lotes l ON l.id = m.lote_id
	                    WHERE d.referencia_tipo = 'VENTA'`
)

func nuevaVenta() uuid.UUID { return uuid.Must(uuid.NewV7()) }

// emitir un evento de Ventas y devolver los nombres de los que publicó Inventario.
func (a *api) emitir(t *testing.T, tipo string, venta uuid.UUID, d obj) string {
	t.Helper()
	n := len(a.eventos(t))
	if err := a.recibir(t.Context(), a.app, tipo, venta, d); err != nil {
		t.Fatalf("%s: %v", tipo, err)
	}
	return a.nombres(t, n)
}

func datosVenta(lineas []obj) obj { return obj{"establecimientoId": ref(tA, "EST"), "lineas": lineas} }

func (a *api) reservar(t *testing.T, venta uuid.UUID, lineas ...obj) string {
	t.Helper()
	return a.emitir(t, natsapi.TipoVentaPorConfirmar, venta, datosVenta(lineas))
}

func (a *api) confirmar(t *testing.T, venta uuid.UUID, lineas ...obj) string {
	t.Helper()
	return a.emitir(t, natsapi.TipoVentaConfirmada, venta, con(datosVenta(lineas), comprobante(412)))
}

func comprobante(n int) obj {
	return obj{"comprobante": obj{"tipo": "01", "serie": "F001", "numero": n}}
}

func (a *api) anular(t *testing.T, venta uuid.UUID) string {
	t.Helper()
	return a.emitir(t, natsapi.TipoVentaAnulada, venta, obj{"via": "BAJA"})
}

// ultimo evento publicado de ese nombre.
func (a *api) ultimo(t *testing.T, nombre string) evento {
	t.Helper()
	evs := a.eventos(t)
	for i := len(evs) - 1; i >= 0; i-- {
		if strings.Split(evs[i].tipo, ".")[3] == nombre {
			return evs[i]
		}
	}
	t.Fatalf("no se publicó %s", nombre)
	return evento{}
}

// faltantes de StockInsuficiente o DescuadreInventario: "línea:solicitado/disponible".
func faltantes(e evento) string {
	var out []string
	for _, l := range e.data["lineas"].([]any) {
		l := l.(obj)
		out = append(out, fmt.Sprintf("%s:%s/%s", l["lineaId"], l["solicitado"], l["disponible"]))
	}
	return strings.Join(out, " ")
}

// Escenario 1 del legado (INV-02), corregido por ADR-011: agregar líneas no
// toca el stock; al emitir se reserva, al confirmar sale y al anular vuelve.
func TestVenta_Escenario1_ReservaConfirmaAnula(t *testing.T) {
	a := nuevaAPI(t)
	a.ingresar(t, linea(tA, "SIN/UND", "30", "costoUnitario", "2")).estado(201)
	v, l := nuevaVenta(), lineaVenta("1", "SIN/CJ", 2)

	comprobar(t, "reserva", a.reservar(t, v, l), "StockReservado StockActualizado")
	comprobar(t, "reservado", a.ver(t, verStock), "SIN 30/24")
	r := a.ultimo(t, "StockReservado")
	vence, err := time.Parse(time.RFC3339, r.data["expiraEn"].(string))
	if falta := time.Until(vence); err != nil || falta < 100*time.Second || falta > 130*time.Second {
		t.Errorf("expira en %v (err=%v), se esperaban 2 min", falta, err)
	}
	comprobar(t, "agregado", r.agregado, r.data["reservaId"].(string))
	// Lo reservado no se puede retirar (INV-R6).
	a.retirar(t, linea(tA, "SIN/UND", "7")).errores("lineas[0].disponible")

	comprobar(t, "confirmación", a.confirmar(t, v, l), "StockDescontado MovimientoInventarioRegistrado StockActualizado")
	comprobar(t, "descontado", a.ver(t, verStock), "SIN 6/0")
	comprobar(t, "reserva consumida", a.ver(t, verReservas), "CONSUMIDA 1:-×24")
	d := a.ultimo(t, "StockDescontado")
	dl := d.data["lineas"].([]any)[0].(obj)
	comprobar(t, "StockDescontado", fmt.Sprintf("%v %v %v@%v", d.agregado == v.String(), d.data["reservaId"] == r.data["reservaId"], dl["cantidadBase"], dl["costoUnitario"]), "true true 24@2")
	doc := a.ultimo(t, "MovimientoInventarioRegistrado").data
	comprobar(t, "documento", fmt.Sprint(doc["tipo"], doc["referencia"], doc["motivoCodigo"], doc["creadoPor"]),
		fmt.Sprint("VENTA", obj{"tipo": "VENTA", "id": v.String(), "numero": "F001-00000412"}, nil, nil))

	// El reingreso vuelve a su costo original y recalcula el promedio (R610): (6×2 + 6×5 + 24×2) / 36 = 2.5.
	a.ingresar(t, linea(tA, "SIN/UND", "6", "costoUnitario", "5")).estado(201)
	comprobar(t, "anulación", a.anular(t, v), "MovimientoInventarioRegistrado StockActualizado")
	comprobar(t, "kardex", a.ver(t, verKardexVentas),
		"REVERSION_VENTA SIN 24→36@2 2x12 F001-00000412 | SALIDA_VENTA SIN -24→6@2 2x12 F001-00000412")
	comprobar(t, "existencia", a.ver(t, verExistencias), "SIN 36/0 @2.5 v5")
	a.cuadrarVentas(t)
}

// Escenario 2 (candidato 11): la cantidad se compara en unidad base y la
// respuesta es el evento, con lo pedido y lo que hay; no se reserva ninguna.
func TestVenta_Escenario2_StockInsuficiente(t *testing.T) {
	a := nuevaAPI(t)
	a.ingresar(t, linea(tA, "SIN/UND", "20"), linea(tA, "FRA/UND", "5")).estado(201)
	a.lote(t, "L-1", "4", nil)
	v := nuevaVenta()
	antes := a.ver(t, verExistencias) + a.ver(t, verLotes)
	// SIN dos veces: la segunda ve lo que deja la primera.
	ls := []obj{lineaVenta("a", "SIN/CJ", 1), lineaVenta("b", "FRA/UND", 5), lineaVenta("c", "SIN/CJ", 1), lineaVenta("d", "LOT/UND", 6)}
	comprobar(t, "rechazo", a.reservar(t, v, ls...), "StockInsuficiente")
	e := a.ultimo(t, "StockInsuficiente")
	comprobar(t, "faltantes", faltantes(e), "c:12/8 d:6/4")
	comprobar(t, "agregado", e.agregado, v.String())
	comprobar(t, "nada reservado", a.ver(t, verExistencias)+a.ver(t, verLotes)+a.ver(t, verReservas), antes)
	// Con stock, la misma venta se puede reintentar.
	a.ingresar(t, linea(tA, "SIN/UND", "4"), linea(tA, "LOT/UND", "2", "loteNuevo", obj{"codigo": "L-2"})).estado(201)
	comprobar(t, "reintento", a.reservar(t, v, ls...), "StockReservado LoteActualizado LoteActualizado StockActualizado StockBajoMinimo StockActualizado StockActualizado")
	comprobar(t, "todo reservado", a.ver(t, verStock), "FRA 5/5 | LOT 6/6 | SIN 24/24")
	a.cuadrarVentas(t)
}

// Escenario 3 (candidato 12), corregido por INV-R4: nunca un lote vencido
// aunque sea el primero; orden manual y luego el que vence antes.
func TestVenta_Escenario3_LoteVencido(t *testing.T) {
	a := nuevaAPI(t)
	a.lote(t, "VENCIDO", "10", "2020-01-01")
	a.lote(t, "TARDE", "5", "2099-12-31")
	a.lote(t, "PRONTO", "5", "2099-01-01")
	a.sql(t, tA, `UPDATE lotes SET orden = 2 WHERE codigo IN ('TARDE', 'PRONTO')`)
	v, l := nuevaVenta(), lineaVenta("1", "LOT/UND", 8)
	comprobar(t, "reserva", a.reservar(t, v, l), "StockReservado LoteActualizado LoteActualizado StockActualizado")
	comprobar(t, "lotes", a.ver(t, verReservas), "VIGENTE 1:PRONTO×5,1:TARDE×3")
	rl := a.ultimo(t, "StockReservado").data["lineas"].([]any)
	if len(rl) != 1 || rl[0].(obj)["cantidadBase"] != "8" || len(rl[0].(obj)["lotes"].([]any)) != 2 {
		t.Errorf("StockReservado: %v", rl)
	}
	// Vence entre la reserva y la confirmación, y luego se desactiva: sale y vuelve a ese mismo lote (H-INV-02, R603).
	a.sql(t, tA, `UPDATE lotes SET fecha_vencimiento = '2020-01-01' WHERE codigo = 'PRONTO'`)
	a.confirmar(t, v, l)
	comprobar(t, "descontado", a.ver(t, verStockLotes), "PRONTO 0/0 | TARDE 2/0 | VENCIDO 10/0")
	a.sql(t, tA, `UPDATE lotes SET activo = false WHERE codigo = 'PRONTO'`)
	comprobar(t, "anulación", a.anular(t, v), "MovimientoInventarioRegistrado LoteActualizado LoteActualizado StockActualizado")
	comprobar(t, "reingreso", a.ver(t, verStockLotes), "PRONTO 5/0 | TARDE 5/0 | VENCIDO 10/0")
	comprobar(t, "kardex", a.ver(t, verKardexVentas), "REVERSION_VENTA LOT PRONTO 5→20 5x1 F001-00000412 | REVERSION_VENTA LOT TARDE 3→15 3x1 F001-00000412 | "+
		"SALIDA_VENTA LOT PRONTO -5→12 5x1 F001-00000412 | SALIDA_VENTA LOT TARDE -3→17 3x1 F001-00000412")
	a.cuadrarVentas(t)
}

// Escenario 4 (`get(0)` sobre una lista vacía → 500): sin lotes disponibles
// es una venta sin stock, no un error.
func TestVenta_Escenario4_SinLotes(t *testing.T) {
	a := nuevaAPI(t)
	comprobar(t, "sin existencia", a.reservar(t, nuevaVenta(), lineaVenta("1", "LOT/UND", 1), lineaVenta("2", "SIN/UND", 1)), "StockInsuficiente")
	comprobar(t, "faltantes", faltantes(a.ultimo(t, "StockInsuficiente")), "1:1/0 2:1/0")
	a.lote(t, "VENCIDO", "10", "2020-01-01")
	comprobar(t, "solo vencidos", a.reservar(t, nuevaVenta(), lineaVenta("1", "LOT/UND", 1)), "StockInsuficiente")
	comprobar(t, "faltantes", faltantes(a.ultimo(t, "StockInsuficiente")), "1:1/0")
	comprobar(t, "stock", a.ver(t, verStock)+a.ver(t, verReservas), "LOT 10/0")
}

// ADR-015: repetidos con otro id (Ventas reenvía) no reservan, descuentan ni
// reingresan dos veces. El mismo id lo descarta la inbox (TestVentas_NATS).
func TestVenta_Duplicados(t *testing.T) {
	a := nuevaAPI(t)
	a.ingresar(t, linea(tA, "SIN/UND", "30")).estado(201)
	v, l := nuevaVenta(), lineaVenta("1", "SIN/CJ", 1)
	a.reservar(t, v, l)
	primera := a.ultimo(t, "StockReservado")
	comprobar(t, "PorConfirmar repetido", a.reservar(t, v, l), "StockReservado")
	if e := a.ultimo(t, "StockReservado"); fmt.Sprint(e.data) != fmt.Sprint(primera.data) {
		t.Errorf("la repetición es otra reserva:\n%v\n%v", primera.data, e.data)
	}
	comprobar(t, "una reserva", a.ver(t, verStock), "SIN 30/12")
	a.confirmar(t, v, l)
	comprobar(t, "Confirmada repetida", a.confirmar(t, v, l), "")
	comprobar(t, "PorConfirmar atrasado", a.reservar(t, v, l), "")
	comprobar(t, "un descuento", a.ver(t, verStock), "SIN 18/0")
	a.anular(t, v)
	comprobar(t, "Anulada repetida", a.anular(t, v), "")
	comprobar(t, "Confirmada atrasada", a.confirmar(t, v, l), "")
	comprobar(t, "un reingreso", a.ver(t, verStock), "SIN 30/0")
	a.cuadrarVentas(t)
}

// Eventos fuera de orden (ADR-015): el estado final es el mismo.
func TestVenta_Desorden(t *testing.T) {
	a := nuevaAPI(t)
	a.ingresar(t, linea(tA, "SIN/UND", "30")).estado(201)
	l := lineaVenta("1", "SIN/CJ", 1)

	// Confirmada sin reserva (R612): descuenta; la reserva atrasada se ignora.
	v := nuevaVenta()
	comprobar(t, "sin reserva", a.confirmar(t, v, l), "StockDescontado MovimientoInventarioRegistrado StockActualizado")
	if r := a.ultimo(t, "StockDescontado").data["reservaId"]; r != nil {
		t.Errorf("reservaId %v, se esperaba null", r)
	}
	comprobar(t, "reserva atrasada", a.reservar(t, v, l), "")
	comprobar(t, "descontado", a.ver(t, verStock), "SIN 18/0")

	// Anulada antes que Confirmada: se libera y ya no se descuenta.
	v = nuevaVenta()
	a.reservar(t, v, l)
	comprobar(t, "anulada reservada", a.anular(t, v), "ReservaLiberada StockActualizado")
	e := a.ultimo(t, "ReservaLiberada")
	comprobar(t, "ReservaLiberada", fmt.Sprintf("%v v%d %v", e.data["motivo"], e.version, e.data["ventaId"] == v.String()), "ANULADA v2 true")
	comprobar(t, "confirmada tras anular", a.confirmar(t, v, l)+a.reservar(t, v, l), "")

	// Anulada antes que todo: solo queda registrada.
	v = nuevaVenta()
	comprobar(t, "anulada primero", a.anular(t, v)+a.reservar(t, v, l)+a.confirmar(t, v, l)+a.anular(t, v), "")
	comprobar(t, "omitidos", a.ver(t, `SELECT tipo FROM eventos_omitidos`), natsapi.TipoVentaAnulada)
	comprobar(t, "sin cambios", a.ver(t, verStock), "SIN 18/0")
	a.cuadrarVentas(t)
}

// INV-R5 con reloj simulado: expira, se libera una sola vez y la venta puede
// reservar otra vez o confirmarse con lo que haya (R605, R608, R609).
func TestVenta_Expiracion(t *testing.T) {
	a := nuevaAPI(t)
	repo := pg.NuevoRepositorio(a.app)
	expirar := func(dentro time.Duration) int {
		t.Helper()
		n, err := expiracion.Liberar(t.Context(), repo, a.svc, time.Now().Add(dentro))
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	a.ingresar(t, linea(tA, "SIN/UND", "12", "costoUnitario", "3")).estado(201)
	a.lote(t, "L-1", "5", nil)
	v, ls := nuevaVenta(), []obj{lineaVenta("1", "SIN/UND", 12), lineaVenta("2", "LOT/UND", 5)}
	a.reservar(t, v, ls...)
	if n := expirar(time.Minute); n != 0 {
		t.Fatalf("liberó %d antes de vencer", n)
	}
	if n, err := repo.ReservasVigentes(t.Context()); n != 1 || err != nil {
		t.Errorf("%d vigentes, err=%v", n, err)
	}
	n := len(a.eventos(t))
	// Varias instancias del job a la vez: una sola la libera.
	var wg sync.WaitGroup
	liberadas := make([]int, 8)
	for i := range liberadas {
		wg.Go(func() {
			var err error
			if liberadas[i], err = expiracion.Liberar(t.Context(), repo, a.svc, time.Now().Add(3*time.Minute)); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	total := 0
	for _, x := range liberadas {
		total += x
	}
	if total != 1 {
		t.Errorf("la liberaron %d veces", total)
	}
	comprobar(t, "liberación", a.nombres(t, n), "ReservaLiberada LoteActualizado StockActualizado StockActualizado")
	comprobar(t, "motivo", a.ultimo(t, "ReservaLiberada").data["motivo"].(string), "EXPIRADA")
	comprobar(t, "liberado", a.ver(t, verStock), "LOT 5/0 | SIN 12/0")

	// Reintento de Ventas (R607): otra reserva.
	vieja := a.ultimo(t, "StockReservado").data["reservaId"]
	a.reservar(t, v, ls...)
	if nueva := a.ultimo(t, "StockReservado").data["reservaId"]; nueva == vieja {
		t.Error("reutilizó la reserva expirada")
	}
	comprobar(t, "reservas", a.ver(t, verReservas), "LIBERADA EXPIRADA 1:-×12,2:L-1×5 | VIGENTE 1:-×12,2:L-1×5")
	expirar(3 * time.Minute)

	// Se confirma con la reserva vencida y ya solo quedan 5 de 12 y 0 de 5.
	a.retirar(t, linea(tA, "SIN/UND", "7"), linea(tA, "LOT/UND", "5")).estado(201)
	comprobar(t, "confirmación", a.confirmar(t, v, ls...), "StockDescontado DescuadreInventario MovimientoInventarioRegistrado StockActualizado")
	comprobar(t, "descuadre", faltantes(a.ultimo(t, "DescuadreInventario")), "1:12/5 2:5/0")
	comprobar(t, "kardex", a.ver(t, verKardexVentas),
		"FALTANTE_VENTA LOT -5→0 5x1 F001-00000412 | FALTANTE_VENTA SIN -7→0@3 7x1 F001-00000412 | SALIDA_VENTA SIN -5→0@3 5x1 F001-00000412")
	a.cuadrarVentas(t)
	// Anular devuelve lo descontado, no lo vendido.
	a.anular(t, v)
	comprobar(t, "reingreso", a.ver(t, verStock), "LOT 0/0 | SIN 5/0")
	a.cuadrarVentas(t)

	// Todo faltante: no hay nada que devolver.
	v = nuevaVenta()
	comprobar(t, "todo faltante", a.confirmar(t, v, lineaVenta("1", "LOT/UND", 2)), "StockDescontado DescuadreInventario MovimientoInventarioRegistrado")
	comprobar(t, "anular todo faltante", a.anular(t, v), "")
	a.cuadrarVentas(t)
}

// El TTL pasó y el job aún no corrió: el reintento libera y vuelve a reservar;
// la confirmación usa la reserva, que nadie más pudo tomar.
func TestVenta_VencidaSinLiberar(t *testing.T) {
	a := nuevaAPI(t)
	a.ventas = natsapi.Ventas(aplicacion.NuevoServicio(pg.NuevoRepositorio(a.app), time.Microsecond))
	a.ingresar(t, linea(tA, "SIN/UND", "12")).estado(201)
	v, l := nuevaVenta(), lineaVenta("1", "SIN/CJ", 1)
	a.reservar(t, v, l)
	comprobar(t, "reintento", a.reservar(t, v, l), "ReservaLiberada StockReservado StockActualizado")
	comprobar(t, "reservado una vez", a.ver(t, verStock), "SIN 12/12")
	comprobar(t, "reservas", a.ver(t, verReservas), "LIBERADA EXPIRADA 1:-×12 | VIGENTE 1:-×12")
	a.confirmar(t, v, l)
	if a.ultimo(t, "StockDescontado").data["reservaId"] == nil {
		t.Error("no usó la reserva")
	}
	comprobar(t, "descontado", a.ver(t, verStock), "SIN 0/0")
	a.cuadrarVentas(t)
}

// R617: la venta se vuelve a emitir con otras líneas y su reserva sigue
// vigente. La nueva la reemplaza, contando con lo que retenía la anterior.
func TestVenta_ReservaDeOtrasLineas(t *testing.T) {
	a := nuevaAPI(t)
	a.ingresar(t, linea(tA, "SIN/UND", "30"), linea(tA, "FRA/UND", "30")).estado(201)
	a.lote(t, "L-1", "5", nil)
	a.lote(t, "L-2", "5", nil)
	v := nuevaVenta()
	a.reservar(t, v, lineaVenta("1", "SIN/UND", 20), lineaVenta("2", "LOT/UND", 7))
	otras := []obj{lineaVenta("1", "SIN/UND", 25), lineaVenta("3", "FRA/UND", 5)}
	comprobar(t, "otras líneas", a.reservar(t, v, otras...),
		"ReservaLiberada StockReservado LoteActualizado LoteActualizado StockActualizado StockBajoMinimo StockActualizado StockActualizado")
	comprobar(t, "reservado", a.ver(t, verStock), "FRA 30/5 | LOT 10/0 | SIN 30/25")
	comprobar(t, "reservas", a.ver(t, verReservas), "LIBERADA EXPIRADA 1:-×20,2:L-1×5,2:L-2×2 | VIGENTE 1:-×25,3:-×5")
	a.cuadrarVentas(t)

	// Cada diferencia cuenta: la cantidad, el producto, una línea menos.
	for _, ls := range [][]obj{
		{lineaVenta("1", "SIN/UND", 24), lineaVenta("3", "FRA/UND", 5)},
		{lineaVenta("1", "FRA/UND", 24), lineaVenta("3", "FRA/UND", 5)},
		{lineaVenta("1", "FRA/UND", 24)},
	} {
		if s := a.reservar(t, v, ls...); !strings.HasPrefix(s, "ReservaLiberada StockReservado ") {
			t.Errorf("%v: %s", ls, s)
		}
	}
	// Las mismas en otro orden o en otra unidad no son otras.
	a.reservar(t, v, lineaVenta("1", "SIN/CJ", 1), lineaVenta("2", "FRA/UND", 1))
	comprobar(t, "las mismas", a.reservar(t, v, lineaVenta("2", "FRA/UND", 1), lineaVenta("1", "SIN/UND", 12)), "StockReservado")

	// Si las nuevas no alcanzan, la anterior se suelta igual: ya no es de la venta.
	comprobar(t, "insuficiente", a.reservar(t, v, lineaVenta("1", "FRA/UND", 1), lineaVenta("2", "SIN/UND", 31), lineaVenta("3", "LOT/UND", 1)),
		"ReservaLiberada StockInsuficiente StockActualizado StockActualizado")
	comprobar(t, "faltantes", faltantes(a.ultimo(t, "StockInsuficiente")), "2:31/30")
	comprobar(t, "nada reservado", a.ver(t, verStock), "FRA 30/0 | LOT 10/0 | SIN 30/0")
	comprobar(t, "reintento", a.reservar(t, v, lineaVenta("1", "FRA/UND", 1)), "StockReservado StockActualizado")
	a.cuadrarVentas(t)
}

// R618: se confirma algo distinto de lo reservado. Manda lo confirmado, que
// puede tomar lo que retenía la reserva; lo que no alcance es faltante.
func TestVenta_ConfirmaOtrasLineas(t *testing.T) {
	a := nuevaAPI(t)
	a.ingresar(t, linea(tA, "SIN/UND", "30"), linea(tA, "FRA/UND", "3")).estado(201)
	a.lote(t, "L-1", "5", nil)
	v := nuevaVenta()
	a.reservar(t, v, lineaVenta("1", "SIN/UND", 25), lineaVenta("2", "LOT/UND", 5))
	reserva := a.ultimo(t, "StockReservado").data["reservaId"]
	comprobar(t, "confirmación", a.confirmar(t, v, lineaVenta("1", "SIN/UND", 10), lineaVenta("3", "FRA/UND", 5), lineaVenta("4", "LOT/UND", 4)),
		"StockDescontado DescuadreInventario MovimientoInventarioRegistrado LoteActualizado StockActualizado StockActualizado StockActualizado")
	if d := a.ultimo(t, "StockDescontado").data["reservaId"]; d != reserva {
		t.Errorf("reservaId %v, se esperaba %v", d, reserva)
	}
	comprobar(t, "descuadre", faltantes(a.ultimo(t, "DescuadreInventario")), "3:5/3")
	comprobar(t, "stock", a.ver(t, verStock)+" | "+a.ver(t, verStockLotes), "FRA 0/0 | LOT 1/0 | SIN 20/0 | L-1 1/0")
	comprobar(t, "reservas", a.ver(t, verReservas), "CONSUMIDA 1:-×25,2:L-1×5")
	a.cuadrarVentas(t)
	a.anular(t, v)
	comprobar(t, "reingreso", a.ver(t, verStock), "FRA 3/0 | LOT 5/0 | SIN 30/0")
	a.cuadrarVentas(t)
}

// La reserva es de otro establecimiento: se libera allá y se reserva o se
// descuenta en el de la venta.
func TestVenta_OtroEstablecimiento(t *testing.T) {
	a := nuevaAPI(t)
	a.ingresar(t, linea(tA, "SIN/UND", "30")).estado(201)
	otro := uuid.NewString()
	verEst := `SELECT CASE WHEN establecimiento_id = '` + otro + `' THEN 'otro' ELSE 'EST' END || ' ' || trim_scale(fisico)::text || '/' || trim_scale(reservado)::text FROM existencias`
	a.sql(t, tA, `INSERT INTO existencias (tenant_id, producto_id, establecimiento_id, fisico) VALUES ('{T}', $1, $2, 8)`, ref(tA, "SIN"), otro)
	v, l := nuevaVenta(), lineaVenta("1", "SIN/UND", 5)
	alla := con(datosVenta([]obj{l}), obj{"establecimientoId": otro})
	a.reservar(t, v, l)
	comprobar(t, "reserva allá", a.emitir(t, natsapi.TipoVentaPorConfirmar, v, alla), "ReservaLiberada StockActualizado StockReservado StockActualizado StockBajoMinimo")
	comprobar(t, "reservado", a.ver(t, verEst), "EST 30/0 | otro 8/5")
	comprobar(t, "confirma aquí", a.confirmar(t, v, l), "ReservaLiberada StockActualizado StockDescontado MovimientoInventarioRegistrado StockActualizado")
	comprobar(t, "descontado", a.ver(t, verEst), "EST 25/0 | otro 8/0")
}

// INV-NF3: reemplazar una reserva vencida bloquea todos los lotes a la vez y
// por id, igual que PUT /lotes/orden. Aquí otra transacción tiene el primero y
// después pide el segundo, que es el reservado.
func TestVenta_ReemplazoSinDeadlock(t *testing.T) {
	a := nuevaAPI(t)
	a.ventas = natsapi.Ventas(aplicacion.NuevoServicio(pg.NuevoRepositorio(a.app), time.Microsecond))
	a.lote(t, "L-1", "5", nil)
	a.lote(t, "L-2", "5", nil)
	a.sql(t, tA, `UPDATE lotes SET orden = CASE WHEN id = (SELECT id FROM lotes ORDER BY id LIMIT 1) THEN 2 ELSE 1 END`)
	v, l := nuevaVenta(), lineaVenta("1", "LOT/UND", 2)
	a.reservar(t, v, l)
	res := make(chan error, 1)
	err := datos.InTenantTx(tenant.With(t.Context(), tA), a.app, func(tx pgx.Tx) error {
		if _, err := tx.Exec(t.Context(), `SELECT id FROM lotes ORDER BY id LIMIT 1 FOR UPDATE`); err != nil {
			return err
		}
		go func() { res <- a.recibir(t.Context(), a.app, natsapi.TipoVentaPorConfirmar, v, datosVenta([]obj{l})) }()
		for esperando := false; !esperando; time.Sleep(10 * time.Millisecond) {
			if err := tx.QueryRow(t.Context(), `SELECT EXISTS (SELECT FROM pg_locks WHERE NOT granted AND pg_backend_pid() = ANY(pg_blocking_pids(pid)))`).Scan(&esperando); err != nil {
				return err
			}
		}
		_, err := tx.Exec(t.Context(), `SELECT id FROM lotes ORDER BY id FOR UPDATE`)
		return err
	})
	if errReserva := <-res; err != nil || errReserva != nil {
		t.Errorf("lotes: %v; reserva: %v", err, errReserva)
	}
	a.cuadrarVentas(t)
}

// INV-NF5: el job ve las vencidas de todas las empresas y libera cada una en
// la suya; una empresa no ve ni libera las de otra.
func TestVenta_ExpiracionDosEmpresas(t *testing.T) {
	a := nuevaAPI(t)
	repo := pg.NuevoRepositorio(a.app)
	a.ingresar(t, linea(tA, "SIN/UND", "30")).estado(201)
	a.reservar(t, nuevaVenta(), lineaVenta("1", "SIN/UND", 4))
	a.sql(t, tB, `INSERT INTO existencias (tenant_id, producto_id, establecimiento_id, fisico, reservado) VALUES ('{T}', $1, $2, 9, 3)`, ref(tB, "SIN"), ref(tB, "EST"))
	a.sql(t, tB, `INSERT INTO reservas (id, tenant_id, venta_id, estado, expira_en) VALUES ($1, '{T}', $1, 'VIGENTE', now())`, ref(tB, "RES"))
	a.sql(t, tB, `INSERT INTO reserva_lineas (reserva_id, tenant_id, linea_id, producto_id, establecimiento_id, cantidad_base) VALUES ($1, '{T}', '1', $2, $3, 3)`,
		ref(tB, "RES"), ref(tB, "SIN"), ref(tB, "EST"))
	stockB := `SELECT trim_scale(fisico)::text || '/' || trim_scale(reservado)::text FROM existencias`
	hasta := time.Now().Add(time.Hour)

	vencidas, err := repo.ReservasVencidas(t.Context(), hasta, 10)
	if err != nil || len(vencidas) != 2 {
		t.Fatalf("vencidas %v, err=%v", vencidas, err)
	}
	// La de B desde A: RLS no la deja ver.
	if ok, err := a.svc.LiberarVencida(tenant.With(t.Context(), tA), uuid.MustParse(ref(tB, "RES")), hasta); ok || err != nil {
		t.Errorf("A liberó la reserva de B: %v, err=%v", ok, err)
	}
	comprobar(t, "B intacta", a.texto(t, tB, stockB), "9/3")
	if n, err := expiracion.Liberar(t.Context(), repo, a.svc, hasta); n != 2 || err != nil {
		t.Errorf("liberó %d, err=%v", n, err)
	}
	comprobar(t, "A", a.ver(t, verStock), "SIN 30/0")
	comprobar(t, "B", a.texto(t, tB, stockB), "9/0")
	var empresas int
	if err := a.relay.QueryRow(t.Context(), `SELECT count(DISTINCT tenant_id) FROM outbox WHERE tipo LIKE '%.ReservaLiberada.%' AND tenant_id::text = payload->>'tenantid'`).Scan(&empresas); err != nil || empresas != 2 {
		t.Errorf("ReservaLiberada de %d empresas, err=%v", empresas, err)
	}
}

// La métrica de descuadres (alerta) cuenta una vez aunque falle el commit y el
// evento se vuelva a entregar.
func TestVentas_DescuadreTrasCommit(t *testing.T) {
	a := montarAPI(t)
	lector := sdkmetric.NewManualReader()
	otel.SetMeterProvider(sdkmetric.NewMeterProvider(sdkmetric.WithReader(lector)))
	descuadres := func() (n int64) {
		var rm metricdata.ResourceMetrics
		if err := lector.Collect(t.Context(), &rm); err != nil {
			t.Fatal(err)
		}
		for _, sm := range rm.ScopeMetrics {
			for _, m := range sm.Metrics {
				if s, ok := m.Data.(metricdata.Sum[int64]); ok && m.Name == "inventario.descuadres" {
					for _, p := range s.DataPoints {
						n += p.Value
					}
				}
			}
		}
		return n
	}
	// NATS propio: el stream del compartido lo lee también TestVentas_NATS.
	srv, err := testkit.IniciarNATS(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = srv.Terminar(context.Background()) })
	b := bus{entorno: a.entorno, t: t}
	_, b.jsPub = srv.Conectar(t)
	_, b.jsCons = srv.Conectar(t)
	testkit.CrearStreams(t, b.jsPub, "ventas")
	ventas := natsapi.Ventas(a.svc)
	var entregas atomic.Int32
	b.consumir(func(ctx context.Context) error {
		return eventos.Consume(ctx, b.jsCons, eventos.ConsumerSpec{Pool: a.app, Stream: natsapi.StreamVentas, Durable: "descuadre-tras-commit", BackOff: []time.Duration{10 * time.Millisecond}},
			func(ctx context.Context, tx pgx.Tx, e eventos.Event) error {
				if err := ventas(ctx, tx, e); err != nil {
					return err
				}
				if entregas.Add(1) == 1 { // el handler termina bien y el commit falla
					return tx.Conn().Close(ctx)
				}
				return nil
			})
	})
	antes := descuadres()
	ev := ejemplo(t, "ventas/ejemplos/VentaConfirmada")
	ev.TenantID = tA
	if ev.Data, err = json.Marshal(con(data(t, ev), datosVenta([]obj{lineaVenta("1", "SIN/UND", 2)}))); err != nil {
		t.Fatal(err)
	}
	b.publicar(ev)
	b.procesado(ev)
	b.esperar("descuadre contado", func() bool { return descuadres() > antes })
	if n := descuadres() - antes; n != 1 || entregas.Load() != 2 {
		t.Errorf("%d descuadres en %d entregas, se esperaba 1 en 2", n, entregas.Load())
	}
}

// StockBajoMinimo avisa al reservar, que es cuando baja el disponible, y no
// otra vez al confirmar (R613). SIN: mínimo 5.
func TestVenta_StockBajoMinimo(t *testing.T) {
	a := nuevaAPI(t)
	a.ingresar(t, linea(tA, "SIN/UND", "16")).estado(201)
	v, l := nuevaVenta(), lineaVenta("1", "SIN/CJ", 1)
	comprobar(t, "reserva", a.reservar(t, v, l), "StockReservado StockActualizado StockBajoMinimo")
	comprobar(t, "confirmación", a.confirmar(t, v, l), "StockDescontado MovimientoInventarioRegistrado StockActualizado")
}

// H-INV-09, R611: fuera de ACTIVO los eventos solo se registran; una reserva
// que quedó viva al apagar el módulo expira igual.
func TestVenta_EstadoDelModulo(t *testing.T) {
	a := nuevaAPI(t)
	a.ingresar(t, linea(tA, "SIN/UND", "24")).estado(201)
	v, l := nuevaVenta(), lineaVenta("1", "SIN/CJ", 1)
	a.reservar(t, v, l)
	for _, estado := range []string{"APAGADO", "INICIALIZANDO"} {
		a.sql(t, tA, `UPDATE estado_tenant SET estado = $1, modulo_on = $1 <> 'APAGADO'`, estado)
		a.sql(t, tA, `DELETE FROM eventos_omitidos`)
		x := nuevaVenta()
		comprobar(t, estado, a.reservar(t, x, l)+a.confirmar(t, x, l)+a.anular(t, x)+a.confirmar(t, v, l), "")
		comprobar(t, "omitidos", a.ver(t, `SELECT split_part(tipo, '.', 4) || ' ' || count(*) FROM eventos_omitidos GROUP BY tipo`),
			"VentaAnulada 1 | VentaConfirmada 2 | VentaPorConfirmar 1")
		comprobar(t, "sin cambios", a.ver(t, verStock), "SIN 24/12")
	}
	if n, err := expiracion.Liberar(t.Context(), pg.NuevoRepositorio(a.app), a.svc, time.Now().Add(time.Hour)); n != 1 || err != nil {
		t.Errorf("liberó %d, err=%v", n, err)
	}
	comprobar(t, "liberada", a.ver(t, verStock), "SIN 24/0")
	// Un tenant sin estado (sin réplica de Organización) tampoco se controla.
	a.sql(t, tA, `DELETE FROM estado_tenant`)
	comprobar(t, "sin estado", a.reservar(t, nuevaVenta(), l), "")
	a.cuadrarVentas(t)
}

// Un evento fuera de contrato no deja nada escrito.
func TestVenta_Invalidos(t *testing.T) {
	a := nuevaAPI(t)
	a.ingresar(t, linea(tA, "SIN/UND", "24")).estado(201)
	l := lineaVenta("1", "SIN/CJ", 1)
	buena := datosVenta([]obj{l})
	casos := map[string]struct {
		tipo string
		d    obj
	}{
		"sin venta":                {natsapi.TipoVentaPorConfirmar, con(buena, obj{"ventaId": nil})},
		"anulada sin venta":        {natsapi.TipoVentaAnulada, obj{"ventaId": nil, "via": "BAJA"}},
		"sin establecimiento":      {natsapi.TipoVentaPorConfirmar, sin(buena, "establecimientoId")},
		"sin líneas":               {natsapi.TipoVentaPorConfirmar, datosVenta([]obj{})},
		"línea repetida":           {natsapi.TipoVentaPorConfirmar, datosVenta([]obj{l, l})},
		"cantidadBase de otra":     {natsapi.TipoVentaPorConfirmar, datosVenta([]obj{con(l, obj{"cantidadBase": "11"})})},
		"producto sin réplica":     {natsapi.TipoVentaPorConfirmar, datosVenta([]obj{con(l, obj{"productoId": uuid.NewString()})})},
		"confirmada sin número":    {natsapi.TipoVentaConfirmada, buena},
		"tipo que no es de ventas": {"pe.sisventas.ventas.VentaDespachada.v1", buena},
	}
	for _, k := range []string{"lineaId", "productoId", "unidadId", "cantidad", "factor", "cantidadBase"} {
		casos["línea sin "+k] = struct {
			tipo string
			d    obj
		}{natsapi.TipoVentaPorConfirmar, datosVenta([]obj{sin(l, k)})}
	}
	antes := a.ver(t, verExistencias)
	for nombre, c := range casos {
		if err := a.recibir(t.Context(), a.app, c.tipo, nuevaVenta(), c.d); err == nil {
			t.Errorf("%s: se aceptó", nombre)
		}
	}
	comprobar(t, "sin cambios", a.ver(t, verExistencias)+a.ver(t, verReservas), antes)
}

// INV-NF3: ventas con las líneas en orden inverso, confirmaciones, anulaciones,
// expiraciones y retiros a la vez. Un evento no se reintenta aquí, así que un
// deadlock haría fallar la prueba.
func TestVenta_SinDeadlocks(t *testing.T) {
	a := montarAPI(t)
	pool := testkit.Pool(t, a.bd.App+"&pool_max_conns=40")
	repo := pg.NuevoRepositorio(a.app)
	a.ingresar(t, linea(tA, "SIN/UND", "5000", "costoUnitario", "2"), linea(tA, "FRA/UND", "5000")).estado(201)
	for i := range 4 {
		a.lote(t, fmt.Sprint("L-", i), "1500", nil)
	}
	ls := []obj{lineaVenta("1", "SIN/UND", 1), lineaVenta("2", "LOT/UND", 40), lineaVenta("3", "FRA/UND", 1), lineaVenta("4", "LOT/UND", 1)}
	var wg sync.WaitGroup
	for i := range 40 {
		wg.Go(func() {
			mias := slices.Clone(ls)
			if i%2 == 1 {
				slices.Reverse(mias)
			}
			for range 5 {
				v := nuevaVenta()
				pasos := []struct {
					tipo string
					d    obj
				}{{natsapi.TipoVentaPorConfirmar, datosVenta(mias)}, {natsapi.TipoVentaConfirmada, con(datosVenta(mias), comprobante(1))}, {natsapi.TipoVentaAnulada, obj{"via": "INTERNA"}}}
				for _, p := range pasos[:1+i%3] {
					if err := a.recibir(t.Context(), pool, p.tipo, v, p.d); err != nil {
						t.Errorf("%s: %v", p.tipo, err)
					}
				}
			}
		})
	}
	for i := range 4 {
		wg.Go(func() {
			for range 10 {
				if _, err := expiracion.Liberar(t.Context(), repo, a.svc, time.Now().Add(time.Hour)); err != nil {
					t.Errorf("expiración: %v", err)
				}
				if r := a.retirar(t, []obj{linea(tA, "LOT/UND", "2"), linea(tA, "SIN/UND", "1")}[i%2:]...); r.Code != 201 {
					t.Errorf("retiro: %d %s", r.Code, r.Body)
				}
			}
		})
	}
	wg.Wait()
	a.cuadrarVentas(t)
}

// conRace: compilado con -race (race_test.go), que multiplica los tiempos.
var conRace bool

// INV-NF1: reservar una venta de 50 líneas en p95 < 50 ms, con su transacción
// completa. La mitad de los productos trabaja con lotes, dos por línea. Con
// -race solo comprueba que se reserven: el tiempo no es el real.
func TestINVNF1_Reserva50Lineas(t *testing.T) {
	a := montarAPI(t)
	var ls, ingreso []obj
	for i := range 50 {
		p := fmt.Sprintf("NF1-%d", i)
		a.producto(t, p, i%2 == 1)
		if i%2 == 1 {
			for j := range 2 {
				ingreso = append(ingreso, linea(tA, p+"/UND", "1000", "loteNuevo", obj{"codigo": fmt.Sprint("L-", j)}))
			}
		} else {
			ingreso = append(ingreso, linea(tA, p+"/UND", "2000"))
		}
		ls = append(ls, lineaVenta(strconv.Itoa(i+1), p+"/UND", 3))
	}
	a.ingresar(t, ingreso...).estado(201)
	muestras := 300
	if conRace {
		muestras = 30
	}
	tiempos := make([]time.Duration, muestras)
	for i := range tiempos {
		inicio := time.Now()
		if err := a.recibir(t.Context(), a.app, natsapi.TipoVentaPorConfirmar, nuevaVenta(), datosVenta(ls)); err != nil {
			t.Fatal(err)
		}
		tiempos[i] = time.Since(inicio)
	}
	if n := a.contarEventos(t)["StockReservado"]; n != len(tiempos) {
		t.Fatalf("%d reservas", n)
	}
	slices.Sort(tiempos)
	p50, p95 := tiempos[len(tiempos)/2], tiempos[len(tiempos)*95/100]
	t.Logf("50 líneas: p50 %s, p95 %s, máximo %s", p50, p95, tiempos[len(tiempos)-1])
	if p95 >= 50*time.Millisecond && !conRace {
		t.Errorf("p95 %s, máximo 50 ms (INV-NF1)", p95)
	}
}

// La saga por NATS, con el consumidor real y los ejemplos del contrato: el
// mismo evento repetido no hace nada y uno inválido va a la DLQ sin detenerla.
func TestVentas_NATS(t *testing.T) {
	a := nuevaAPI(t)
	b := nuevoBus(t, a.entorno, "ventas")
	b.consumir(func(ctx context.Context) error { return natsapi.ConsumirVentas(ctx, b.jsCons, a.app, a.svc) })

	val, err := contratos.NuevoValidador("../../contratos/eventos")
	if err != nil {
		t.Fatal(err)
	}
	// Los ejemplos, con los productos y la empresa de la prueba.
	leer := func(nombre string) eventos.Event {
		t.Helper()
		ev := ejemplo(t, "ventas/ejemplos/"+nombre)
		ev.ID, ev.TenantID = uuid.Must(uuid.NewV7()), tA
		d := data(t, ev)
		if _, ok := d["lineas"]; ok {
			d["establecimientoId"], d["lineas"] = ref(tA, "EST"), []any{con(d["lineas"].([]any)[0].(obj), obj{"productoId": ref(tA, "SIN"), "unidadId": ref(tA, "SIN/CJ")})}
		}
		crudo, err := json.Marshal(d)
		if err != nil {
			t.Fatal(err)
		}
		ev.Data = crudo
		sobre, err := json.Marshal(ev)
		if err != nil {
			t.Fatal(err)
		}
		if err := val.Validar(ev.Type, sobre); err != nil {
			t.Fatalf("%s: %v", ev.Type, err)
		}
		return ev
	}
	a.ingresar(t, linea(tA, "SIN/UND", "30")).estado(201)
	n := len(a.eventos(t))

	mala := leer("VentaPorConfirmar")
	mala.Data = json.RawMessage(`{"ventaId":"` + uuid.NewString() + `"}`)
	b.publicar(mala)
	b.esperar("DLQ", func() bool { return b.dlq(natsapi.DurableVentas) == 1 })

	por, conf, anul := leer("VentaPorConfirmar"), leer("VentaConfirmada"), leer("VentaAnulada")
	b.publicar(por)
	b.publicar(por)
	b.procesado(por)
	comprobar(t, "reservado", a.ver(t, verStock), "SIN 30/12")
	b.publicar(conf)
	b.publicar(conf)
	b.procesado(conf)
	comprobar(t, "descontado", a.ver(t, verStock), "SIN 18/0")
	b.publicar(por)
	b.publicar(anul)
	b.publicar(anul)
	b.procesado(anul)
	comprobar(t, "reingresado", a.ver(t, verStock), "SIN 30/0")
	comprobar(t, "eventos", a.nombres(t, n), "StockReservado StockActualizado StockDescontado MovimientoInventarioRegistrado StockActualizado MovimientoInventarioRegistrado StockActualizado")
	comprobar(t, "comprobante", a.ver(t, `SELECT DISTINCT referencia_numero FROM documentos_movimiento WHERE referencia_tipo = 'VENTA'`), "F001-00000412")
	if d := b.dlq(natsapi.DurableVentas); d != 1 {
		t.Errorf("%d eventos en la DLQ", d)
	}
	a.cuadrarVentas(t)
}
