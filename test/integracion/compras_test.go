// Compras (07-inventario T5; H-INV-03): ingreso, costos, lotes y reversión,
// con un productor falso de los eventos de Compras.
package integracion_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sygns13/sisventas-v2-libs-go/eventos"
	"github.com/sygns13/sisventas-v2-libs-go/testkit"

	natsapi "github.com/sygns13/sisventas-v2-inventario/internal/adaptadores/nats"
	"github.com/sygns13/sisventas-v2-inventario/internal/contratos"
)

const (
	verReposicion = `SELECT concat_ws(' ', p.codigo || '/' || u.abreviatura, trim_scale(c.costo)::text) FROM costos_reposicion c
	                   JOIN r_productos p ON p.id = c.producto_id JOIN r_producto_unidades u ON u.id = c.producto_unidad_id`
	verKardexCompras = `SELECT concat_ws(' ', d.tipo, m.tipo, p.codigo, l.codigo, trim_scale(m.cantidad_base) || '→' || trim_scale(m.saldo_base) || COALESCE('@' || trim_scale(m.costo_unitario), ''),
	                      'prom ' || trim_scale(m.costo_promedio_resultante), trim_scale(m.cantidad_origen) || 'x' || trim_scale(m.factor), d.creado_por)
	                      FROM movimientos m JOIN documentos_movimiento d ON d.id = m.documento_id JOIN r_productos p ON p.id = m.producto_id LEFT JOIN lotes l ON l.id = m.lote_id
	                     WHERE d.referencia_tipo = 'COMPRA'`
)

// lineaCompra: lo que Compras publica por línea; costo es por esa unidad, sin
// IGV. costoUnitario lleva IGV para comprobar que no se usa.
func lineaCompra(id, unidad string, cantidad int, costo string, extra ...any) obj {
	l := con(lineaVenta(id, unidad, cantidad), obj{"costoUnitario": "999", "costoUnitarioSinIgv": costo})
	for i := 0; i+1 < len(extra); i += 2 {
		l[extra[i].(string)] = extra[i+1]
	}
	return l
}

func lote(codigo string, vence any) obj { return obj{"codigo": codigo, "vencimiento": vence} }

// recepcion de una compra.
type recepcion struct{ compra, id uuid.UUID }

func nuevaRecepcion() recepcion { return recepcion{nuevaVenta(), nuevaVenta()} }

func (r recepcion) datos(lineas ...obj) obj {
	return obj{"compraId": r.compra, "recepcionId": r.id, "establecimientoId": ref(tA, "EST"), "lineas": lineas}
}

// emitirCompra aplica un evento de Compras y devuelve los nombres de los que publicó Inventario.
func (a *api) emitirCompra(t *testing.T, tipo string, r recepcion, version int64, d obj) string {
	t.Helper()
	n := len(a.eventos(t))
	if err := aplicarEvento(t.Context(), a.app, a.compras, tipo, r.compra, version, d); err != nil {
		t.Fatalf("%s: %v", tipo, err)
	}
	return a.nombres(t, n)
}

func (a *api) comprar(t *testing.T, r recepcion, lineas ...obj) string {
	t.Helper()
	return a.emitirCompra(t, natsapi.TipoIngresoRegistrado, r, 3, r.datos(lineas...))
}

func (a *api) revertir(t *testing.T, r recepcion, lineas ...obj) string {
	t.Helper()
	return a.emitirCompra(t, natsapi.TipoIngresoRevertido, r, 7, r.datos(lineas...))
}

// rechazo: la última ReversionIngresoRechazada, "motivo línea|lote:pedido/disponible".
func (a *api) rechazo(t *testing.T, r recepcion) string {
	t.Helper()
	e := a.ultimo(t, "ReversionIngresoRechazada")
	if e.agregado != r.compra.String() || e.data["compraId"] != r.compra.String() || e.version != 7 {
		t.Errorf("ReversionIngresoRechazada de %s v%d: %v", e.agregado, e.version, e.data)
	}
	out := []string{fmt.Sprint(e.data["motivo"])}
	for _, l := range e.data["lineas"].([]any) {
		l := l.(obj)
		quien := l["lineaId"]
		if l["loteId"] != nil {
			quien = a.ver(t, `SELECT codigo FROM lotes WHERE id = '`+l["loteId"].(string)+`'`)
		}
		if quien == nil {
			quien = "-"
		}
		out = append(out, fmt.Sprintf("%s:%s/%s", quien, l["solicitado"], l["disponible"]))
	}
	return strings.Join(out, " ")
}

// permanente: va a la DLQ sin reintentos.
func permanente(err error) bool {
	for ; err != nil; err = errors.Unwrap(err) {
		if fmt.Sprintf("%T", err) == "eventos.errPermanente" {
			return true
		}
	}
	return false
}

// Escenario 8 (INV-08, L8): el stock sube solo cuando la compra se recibe, y
// ahora deja kardex con su costo (corrige INV-12).
func TestCompra_Escenario8_IngresaAlRecibir(t *testing.T) {
	a := nuevaAPI(t)
	r := nuevaRecepcion()
	ls := []obj{lineaCompra("1", "LOT/UND", 4, "5", "lote", lote(" sv-lote-compra ", "2099-06-30")), lineaCompra("2", "SIN/CJ", 2, "36")}
	// Compras no publica nada para Inventario hasta recibir; sus otros eventos no se consumen (TestCompras_NATS).
	comprobar(t, "antes de recibir", a.ver(t, verExistencias)+a.ver(t, verLotes), "")

	comprobar(t, "ingreso", a.comprar(t, r, ls...), "MovimientoInventarioRegistrado LoteActualizado StockActualizado StockActualizado")
	comprobar(t, "existencias", a.ver(t, verExistencias), "LOT 4/0 @5 v1 | SIN 24/0 @3 v1")
	comprobar(t, "lote", a.ver(t, verLotes), "sv-lote-compra 4 2099-06-30 o1 activo v1")
	comprobar(t, "kardex", a.ver(t, verKardexCompras), "COMPRA INGRESO_COMPRA LOT sv-lote-compra 4→4@5 prom 5 4x1 | COMPRA INGRESO_COMPRA SIN 24→24@3 prom 3 2x12")
	comprobar(t, "reposición por unidad comprada", a.ver(t, verReposicion), "LOT/UND 5 | SIN/CJ 36")
	doc := a.ultimo(t, "MovimientoInventarioRegistrado").data
	comprobar(t, "documento", fmt.Sprint(doc["tipo"], doc["referencia"], doc["motivoCodigo"], doc["creadoPor"], doc["establecimientoId"]),
		fmt.Sprint("COMPRA", obj{"tipo": "COMPRA", "id": r.compra.String(), "numero": nil}, nil, nil, ref(tA, "EST")))
	a.cuadrar(t)
}

// R596: promedio ponderado por unidad base, sin IGV; el costo de reposición es
// el de la última compra de esa unidad y un ingreso libre no lo cambia (R599).
func TestCompra_Costos(t *testing.T) {
	a := nuevaAPI(t)
	a.comprar(t, nuevaRecepcion(), lineaCompra("1", "SIN/UND", 12, "3"), lineaCompra("2", "SIN/CJ", 2, "72"))
	comprobar(t, "dos unidades", a.ver(t, verExistencias), "SIN 36/0 @5 v1") // (12×3 + 24×6) / 36
	comprobar(t, "cada unidad la suya", a.ver(t, verReposicion), "SIN/CJ 72 | SIN/UND 3")
	a.ingresar(t, linea(tA, "SIN/UND", "4", "costoUnitario", "9")).estado(201)
	a.comprar(t, nuevaRecepcion(), lineaCompra("1", "SIN/UND", 10, "10.8"))
	comprobar(t, "promedio", a.ver(t, verExistencias), "SIN 50/0 @6.48 v3") // (36×5 + 4×9 + 10×10.8) / 50
	comprobar(t, "solo la comprada", a.ver(t, verReposicion), "SIN/CJ 72 | SIN/UND 10.8")
	// La misma unidad dos veces: manda la última línea. El redondeo es por unidad base.
	a.comprar(t, nuevaRecepcion(), lineaCompra("1", "SIN/CJ", 1, "50"), lineaCompra("2", "SIN/CJ", 1, "40"))
	comprobar(t, "repetida", a.ver(t, verReposicion), "SIN/CJ 40 | SIN/UND 10.8")
	// Una bonificación baja el promedio, pero no toca el de reposición (R628), ni sola ni tras otra línea.
	a.comprar(t, nuevaRecepcion(), lineaCompra("1", "FRA/UND", 5, "0"))
	a.comprar(t, nuevaRecepcion(), lineaCompra("1", "FRA/UND", 5, "4"), lineaCompra("2", "FRA/UND", 10, "0.00"), lineaCompra("3", "SIN/UND", 1, "0"))
	comprobar(t, "bonificación", a.ver(t, verReposicion), "FRA/UND 4 | SIN/CJ 40 | SIN/UND 10.8")
	comprobar(t, "promedio con bonificación", a.ver(t, verExistencias+` WHERE p.codigo = 'FRA'`), "FRA 20/0 @1 v2")
	comprobar(t, "costo por unidad base", a.ver(t, `SELECT trim_scale(costo_unitario)::text FROM movimientos WHERE tipo = 'INGRESO_COMPRA' AND costo_unitario BETWEEN 1 AND 5 AND producto_id = '`+ref(tA, "SIN")+`'`), "3 | 3.333333 | 4.166667")
	a.cuadrar(t)
}

// Un código que ya existe suma a su lote, sin distinguir mayúsculas, y lo
// reactiva; el lote conserva su vencimiento y, si no tenía, toma el de la compra.
func TestCompra_Lotes(t *testing.T) {
	a := nuevaAPI(t)
	con1, sinVence := a.lote(t, "Ñandú", "5", "2099-01-01"), a.lote(t, "L-2", "5", nil)
	a.sql(t, tA, `UPDATE lotes SET orden = 3 WHERE id = $1`, con1)
	a.retirar(t, linea(tA, "LOT/UND", "5", "loteId", sinVence)).estado(201)
	a.sql(t, tA, `UPDATE lotes SET activo = false WHERE id = $1`, sinVence)
	comprobar(t, "eventos", a.comprar(t, nuevaRecepcion(),
		lineaCompra("1", "LOT/UND", 1, "2", "lote", lote("ÑANDÚ", "2100-12-31")),
		lineaCompra("2", "LOT/CJ", 1, "24", "lote", lote("l-2", "2098-01-01")),
		// Un lote nuevo en dos líneas: uno solo, con el orden del último activo (R598).
		lineaCompra("3", "LOT/UND", 3, "2", "lote", obj{"codigo": "Nuevo"}),
		lineaCompra("4", "LOT/CJ", 1, "24", "lote", lote("NUEVO", "2097-01-01")),
		// Vencido: entra igual, pero no se vende (INV-R4).
		lineaCompra("5", "LOT/UND", 7, "2", "lote", lote("VENCIDO", "2020-01-01")),
		// Un producto sin lotes ignora el de su línea.
		lineaCompra("6", "SIN/UND", 1, "2", "lote", lote("X", nil)),
	), "MovimientoInventarioRegistrado LoteActualizado LoteActualizado LoteActualizado LoteActualizado StockActualizado StockActualizado")
	comprobar(t, "lotes", a.ver(t, verLotes), "L-2 12 2098-01-01 o1 activo v3 | Ñandú 6 2099-01-01 o3 activo v2 | Nuevo 15 2097-01-01 o3 activo v1 | VENCIDO 7 2020-01-01 o3 activo v1")
	comprobar(t, "existencias", a.ver(t, verStock), "LOT 40/0 | SIN 1/0")
	// Otro establecimiento tiene sus propios lotes.
	r := nuevaRecepcion()
	a.emitirCompra(t, natsapi.TipoIngresoRegistrado, r, 1, con(r.datos(lineaCompra("1", "LOT/UND", 1, "2", "lote", lote("Nuevo", nil))), obj{"establecimientoId": ref(tA, "EST2")}))
	comprobar(t, "por establecimiento", a.ver(t, `SELECT count(DISTINCT establecimiento_id)::text FROM lotes WHERE codigo = 'Nuevo'`), "2")
	a.cuadrar(t)
}

// La reversión retira lo que dice el kardex, de sus lotes y a su costo, y
// recalcula el promedio; el costo de reposición no vuelve atrás.
func TestCompra_Reversion(t *testing.T) {
	a := nuevaAPI(t)
	a.ingresar(t, linea(tA, "SIN/UND", "12", "costoUnitario", "2")).estado(201)
	a.lote(t, "L-1", "5", nil)
	r := nuevaRecepcion()
	ls := []obj{
		lineaCompra("1", "SIN/CJ", 1, "48"), lineaCompra("2", "SIN/UND", 6, "8"),
		lineaCompra("3", "LOT/UND", 3, "7", "lote", lote("L-1", nil)), lineaCompra("4", "LOT/UND", 2, "7", "lote", lote("L-2", nil)),
	}
	a.comprar(t, r, ls...)
	comprobar(t, "ingresado", a.ver(t, verExistencias), "LOT 10/0 @7 v2 | SIN 30/0 @4 v2")
	// El lote vence y se renombra antes de revertir: sale igual. Las líneas del evento no cuentan.
	a.sql(t, tA, `UPDATE lotes SET fecha_vencimiento = '2020-01-01', codigo = 'L-2B' WHERE codigo = 'L-2'`)
	comprobar(t, "reversión", a.revertir(t, r, lineaCompra("1", "SIN/UND", 1, "1")),
		"MovimientoInventarioRegistrado LoteActualizado LoteActualizado StockActualizado StockActualizado")
	comprobar(t, "existencias", a.ver(t, verExistencias), "LOT 5/0 @7 v3 | SIN 12/0 @2 v3")
	comprobar(t, "lotes", a.ver(t, verStockLotes), "L-1 5/0 | L-2B 0/0")
	comprobar(t, "kardex", a.ver(t, verKardexCompras+` AND d.tipo = 'REVERSION'`), "REVERSION REVERSION_COMPRA LOT L-1 -3→7@7 prom 7 3x1 | REVERSION REVERSION_COMPRA LOT L-2B -2→5@7 prom 7 2x1 | "+
		"REVERSION REVERSION_COMPRA SIN -12→18@4 prom 4 1x12 | REVERSION REVERSION_COMPRA SIN -6→12@8 prom 2 6x1")
	comprobar(t, "reposición", a.ver(t, verReposicion), "LOT/UND 7 | SIN/CJ 48 | SIN/UND 8")
	doc := a.ultimo(t, "MovimientoInventarioRegistrado").data
	comprobar(t, "documento", fmt.Sprint(doc["tipo"], doc["referencia"].(obj)["tipo"], doc["referencia"].(obj)["id"]), fmt.Sprint("REVERSION", "COMPRA", r.compra))

	// Sin nada que quede, o si lo que queda valdría menos de 0, el promedio no cambia.
	b := nuevaRecepcion()
	a.comprar(t, b, lineaCompra("1", "SIN/UND", 12, "20"))
	a.retirar(t, linea(tA, "SIN/UND", "11")).estado(201)
	comprobar(t, "13 a 11", a.ver(t, verExistencias), "LOT 5/0 @7 v3 | SIN 13/0 @11 v5")
	a.revertir(t, b, ls[0])
	comprobar(t, "143 − 240 < 0", a.ver(t, verExistencias), "LOT 5/0 @7 v3 | SIN 1/0 @11 v6")
	a.cuadrar(t)
}

// L3, INV-R6: con el lote parcialmente vendido o reservado no se revierte
// nada, ni lo que sí alcanza, y Compras recibe el detalle.
func TestCompra_ReversionRechazada(t *testing.T) {
	a := nuevaAPI(t)
	a.lote(t, "OTRO", "100", nil) // la existencia alcanza, el lote no
	r := nuevaRecepcion()
	ls := []obj{lineaCompra("1", "SIN/UND", 12, "3"), lineaCompra("2", "LOT/CJ", 1, "24", "lote", lote("L-1", "2099-01-01")),
		lineaCompra("3", "FRA/UND", 5, "1"), lineaCompra("4", "LOT/UND", 1, "2", "lote", lote("L-1", nil))}
	a.comprar(t, r, ls...)
	v, w := nuevaVenta(), nuevaVenta()
	vendido, reservado := lineaVenta("1", "LOT/UND", 4), lineaVenta("1", "FRA/UND", 2)
	a.sql(t, tA, `UPDATE lotes SET orden = 9 WHERE codigo = 'OTRO'`)
	a.confirmar(t, v, vendido)
	a.reservar(t, w, reservado)
	estado := func() string {
		return a.ver(t, verExistencias) + a.ver(t, verLotes) + a.ver(t, verReposicion) + a.ver(t, `SELECT count(*)::text FROM documentos_movimiento`)
	}
	antes := estado()
	comprobar(t, "rechazada", a.revertir(t, r, ls...), "ReversionIngresoRechazada")
	comprobar(t, "detalle", a.rechazo(t, r), "STOCK_INSUFICIENTE L-1:13/9 -:5/3")
	comprobar(t, "sin efectos", estado(), antes)

	// Cuando vuelve lo vendido y lo reservado, otra petición sí se aplica.
	a.anular(t, v)
	comprobar(t, "aún reservado", a.revertir(t, r, ls...)+" "+a.rechazo(t, r), "ReversionIngresoRechazada STOCK_INSUFICIENTE -:5/3")
	a.anular(t, w)
	comprobar(t, "aplicada", strings.Fields(a.revertir(t, r, ls...))[0], "MovimientoInventarioRegistrado")
	comprobar(t, "existencias", a.ver(t, verStock), "FRA 0/0 | LOT 100/0 | SIN 0/0")
	a.cuadrarVentas(t)

	// Si el producto pasó a trabajar con lotes, lo que hay ya no es de esa compra.
	c := nuevaRecepcion()
	a.comprar(t, c, lineaCompra("1", "FRA/UND", 5, "1"))
	a.retirar(t, linea(tA, "FRA/UND", "5")).estado(201)
	a.sql(t, tA, `UPDATE r_productos SET controla_lotes = true WHERE codigo = 'FRA'`)
	a.ingresar(t, linea(tA, "FRA/UND", "9", "loteNuevo", obj{"codigo": "F-1"})).estado(201)
	a.revertir(t, c, lineaCompra("1", "FRA/UND", 5, "1"))
	comprobar(t, "cambió a lotes", a.rechazo(t, c), "STOCK_INSUFICIENTE -:5/0")
	a.cuadrarVentas(t)
}

// Eventos repetidos y en desorden, y una compra que se recibe otra vez: cada
// recepción se ingresa y se revierte una sola vez.
func TestCompra_RepetidosYRecepciones(t *testing.T) {
	a := nuevaAPI(t)
	r, l := nuevaRecepcion(), lineaCompra("1", "SIN/UND", 10, "2")
	// La reversión de lo que nunca ingresó se responde: Compras vuelve a RECIBIDA.
	comprobar(t, "sin ingreso", a.revertir(t, r, l, lineaCompra("2", "SIN/CJ", 1, "2")), "ReversionIngresoRechazada")
	comprobar(t, "motivo", a.rechazo(t, r), "INGRESO_NO_REGISTRADO 1:10/0 2:12/0")
	a.comprar(t, r, l)
	comprobar(t, "ingreso repetido", a.comprar(t, r, l), "")
	a.revertir(t, r, l)
	comprobar(t, "reversión repetida", a.revertir(t, r, l), "")
	comprobar(t, "ingreso atrasado", a.comprar(t, r, l), "")
	comprobar(t, "revertida", a.ver(t, verStock), "SIN 0/0")

	otra := recepcion{r.compra, nuevaVenta()}
	comprobar(t, "otra recepción", a.comprar(t, otra, l), "MovimientoInventarioRegistrado StockActualizado")
	comprobar(t, "ingresada", a.ver(t, verStock), "SIN 10/0")
	comprobar(t, "la anterior sigue revertida", a.revertir(t, r, l), "")
	a.revertir(t, otra, l)
	comprobar(t, "documentos", a.ver(t, `SELECT tipo || ' ' || count(DISTINCT recepcion_id) || ' ' || count(DISTINCT referencia_id) FROM documentos_movimiento GROUP BY tipo`), "COMPRA 2 1 | REVERSION 2 1")

	ajena := recepcion{nuevaVenta(), r.id}
	if err := aplicarEvento(t.Context(), a.app, a.compras, natsapi.TipoIngresoRegistrado, ajena.compra, 1, ajena.datos(l)); !permanente(err) {
		t.Errorf("recepción de otra compra: %v", err)
	}
	a.cuadrar(t)
}

// Fuera de ACTIVO solo se registran (H-INV-09, R611); en un establecimiento
// inactivo se aplican: la mercadería ya entró.
func TestCompra_EstadoDelModuloYEstablecimiento(t *testing.T) {
	a := nuevaAPI(t)
	r, l := nuevaRecepcion(), lineaCompra("1", "SIN/UND", 10, "2")
	a.comprar(t, r, l)
	for _, estado := range []string{"APAGADO", "INICIALIZANDO"} {
		a.sql(t, tA, `UPDATE estado_tenant SET estado = $1, modulo_on = $1 <> 'APAGADO'`, estado)
		a.sql(t, tA, `DELETE FROM eventos_omitidos`)
		comprobar(t, estado, a.comprar(t, nuevaRecepcion(), l)+a.revertir(t, r, l), "")
		comprobar(t, "omitidos", a.ver(t, `SELECT split_part(tipo, '.', 4) FROM eventos_omitidos`), "IngresoMercaderiaRegistrado | IngresoMercaderiaRevertido")
		comprobar(t, "sin cambios", a.ver(t, verExistencias)+a.ver(t, verReposicion), "SIN 10/0 @2 v1SIN/UND 2")
	}
	a.sql(t, tA, `UPDATE estado_tenant SET estado = 'ACTIVO', modulo_on = true`)
	c := nuevaRecepcion()
	d := con(c.datos(l), obj{"establecimientoId": ref(tA, "CERRADO")})
	comprobar(t, "inactivo", a.emitirCompra(t, natsapi.TipoIngresoRegistrado, c, 1, d), "MovimientoInventarioRegistrado StockActualizado")
	comprobar(t, "y se revierte", a.emitirCompra(t, natsapi.TipoIngresoRevertido, c, 2, d), "MovimientoInventarioRegistrado StockActualizado StockBajoMinimo")
	a.cuadrar(t)
}

// Un evento fuera de contrato va a la DLQ y no deja nada escrito; un producto
// que aún no llegó a la réplica se reintenta.
func TestCompra_Invalidos(t *testing.T) {
	a := nuevaAPI(t)
	r, l := nuevaRecepcion(), lineaCompra("1", "SIN/CJ", 1, "3")
	buena := r.datos(l)
	muchas := make([]obj, 1501)
	for i := range muchas {
		muchas[i] = lineaCompra(fmt.Sprint(i), "SIN/UND", 1, "3")
	}
	casos := map[string]obj{
		"sin líneas":           r.datos(),
		"línea repetida":       r.datos(l, l),
		"demasiadas líneas":    r.datos(muchas...),
		"cantidadBase de otra": r.datos(con(l, obj{"cantidadBase": "11"})),
		"costo negativo":       r.datos(con(l, obj{"costoUnitarioSinIgv": "-1"})),
		"sin lote":             r.datos(l, lineaCompra("2", "LOT/UND", 1, "3")),
		"lote sin código":      r.datos(l, lineaCompra("2", "LOT/UND", 1, "3", "lote", lote(" ", nil))),
		"código largo":         r.datos(l, lineaCompra("2", "LOT/UND", 1, "3", "lote", lote(strings.Repeat("x", 61), nil))),
		"vencimiento inválido": r.datos(l, lineaCompra("2", "LOT/UND", 1, "3", "lote", lote("L", "2027-02-30"))),
		"saldo fuera de rango": r.datos(con(l, obj{"cantidad": "999999999999", "factor": "1", "cantidadBase": "999999999999"}), con(l, obj{"lineaId": "2"})),
	}
	for _, k := range []string{"compraId", "recepcionId", "establecimientoId"} {
		casos["sin "+k] = sin(buena, k)
	}
	for _, k := range []string{"lineaId", "productoId", "unidadId", "cantidad", "factor", "cantidadBase", "costoUnitarioSinIgv"} {
		casos["línea sin "+k] = r.datos(sin(l, k))
	}
	for nombre, d := range casos {
		if err := aplicarEvento(t.Context(), a.app, a.compras, natsapi.TipoIngresoRegistrado, r.compra, 1, d); !permanente(err) {
			t.Errorf("%s: %v", nombre, err)
		}
	}
	if err := aplicarEvento(t.Context(), a.app, a.compras, "pe.sisventas.compras.CompraRegistrada.v1", r.compra, 1, buena); !permanente(err) {
		t.Errorf("tipo que no se consume: %v", err)
	}
	if err := aplicarEvento(t.Context(), a.app, a.compras, natsapi.TipoIngresoRegistrado, r.compra, 1, r.datos(con(l, obj{"productoId": uuid.NewString()}))); err == nil || permanente(err) {
		t.Errorf("producto sin réplica: %v", err)
	}
	comprobar(t, "sin cambios", a.ver(t, verExistencias)+a.ver(t, verLotes)+a.ver(t, verReposicion)+a.nombres(t, 0), "")
}

// Si a la vez alguien renombra un lote con el código de uno nuevo, el evento
// no es definitivo: al reintentar suma a ese lote.
func TestCompra_LoteRenombradoALaVez(t *testing.T) {
	a := nuevaAPI(t)
	id := a.lote(t, "VIEJO", "5", nil)
	r, l := nuevaRecepcion(), lineaCompra("1", "LOT/UND", 1, "2", "lote", lote("NUEVO", nil))
	fin := make(chan error, 1)
	if err := a.enTenant(t.Context(), tA, func(tx pgx.Tx) error {
		if _, err := tx.Exec(t.Context(), `UPDATE lotes SET codigo = 'nuevo' WHERE id = $1`, id); err != nil {
			return err
		}
		go func() {
			fin <- aplicarEvento(t.Context(), a.app, a.compras, natsapi.TipoIngresoRegistrado, r.compra, 1, r.datos(l))
		}()
		bus{entorno: a.entorno, t: t}.esperar("el ingreso espera al renombrado", func() bool {
			var n int
			err := a.relay.QueryRow(t.Context(), `SELECT count(*) FROM pg_locks WHERE NOT granted AND pid IN (SELECT pid FROM pg_stat_activity WHERE datname = current_database())`).Scan(&n)
			return err == nil && n > 0
		})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := <-fin; err == nil || permanente(err) {
		t.Fatalf("se esperaba un error que se reintenta: %v", err)
	}
	a.comprar(t, r, l)
	comprobar(t, "lote", a.ver(t, verStockLotes), "nuevo 6/0")
	a.cuadrar(t)
}

// INV-NF3: compras y reversiones con las líneas en orden inverso y en dos
// establecimientos, el mismo evento a la vez, ventas y retiros. Un evento no
// se reintenta aquí: un deadlock haría fallar la prueba.
func TestCompra_SinDeadlocks(t *testing.T) {
	a := montarAPI(t)
	pool := testkit.Pool(t, a.bd.App+"&pool_max_conns=40")
	ls := []obj{lineaCompra("1", "SIN/UND", 5, "2"), lineaCompra("2", "LOT/UND", 5, "3", "lote", lote("L-1", nil)),
		lineaCompra("3", "FRA/UND", 5, "1"), lineaCompra("4", "LOT/CJ", 1, "36", "lote", lote("L-2", nil))}
	aplicar := func(p *pgxpool.Pool, fn eventos.Handler, tipo string, id uuid.UUID, d obj) {
		if err := aplicarEvento(t.Context(), p, fn, tipo, id, 1, d); err != nil {
			t.Errorf("%s: %v", tipo, err)
		}
	}
	var wg sync.WaitGroup
	for i := range 24 {
		wg.Go(func() {
			mias := slices.Clone(ls)
			if i%2 == 1 {
				slices.Reverse(mias)
			}
			for range 5 {
				r := nuevaRecepcion()
				d := con(r.datos(mias...), obj{"establecimientoId": ref(tA, []string{"EST", "EST2"}[i/2%2])})
				var par sync.WaitGroup // el mismo ingreso, dos veces a la vez
				for range 2 {
					par.Go(func() { aplicar(pool, a.compras, natsapi.TipoIngresoRegistrado, r.compra, d) })
				}
				par.Wait()
				if i%3 != 0 {
					aplicar(pool, a.compras, natsapi.TipoIngresoRevertido, r.compra, d)
				}
			}
		})
	}
	for i := range 8 {
		wg.Go(func() {
			for range 5 {
				v := nuevaVenta()
				d := con(datosVenta([]obj{lineaVenta("1", "SIN/UND", 1), lineaVenta("2", "LOT/UND", 1)}), comprobante(1))
				d["ventaId"] = v
				aplicar(pool, a.ventas, natsapi.TipoVentaPorConfirmar, v, d)
				aplicar(pool, a.ventas, natsapi.TipoVentaConfirmada, v, d)
				if c := a.retirar(t, []obj{linea(tA, "LOT/UND", "1"), linea(tA, "SIN/UND", "1")}[i%2:]...).Code; c != 201 && c != 422 {
					t.Errorf("retiro: %d", c)
				}
			}
		})
	}
	wg.Wait()
	comprobar(t, "un ingreso por recepción", a.ver(t, `SELECT count(*)::text FROM documentos_movimiento WHERE tipo = 'COMPRA'`), "120")
	n := a.contarEventos(t)
	comprobar(t, "cada reversión tiene su respuesta", a.ver(t, fmt.Sprintf(`SELECT (count(*) + %d)::text FROM documentos_movimiento WHERE tipo = 'REVERSION'`, n["ReversionIngresoRechazada"])), "80")
	a.cuadrarVentas(t)
}

// Por NATS, con el consumidor real y los ejemplos del contrato: el mismo
// evento repetido no hace nada, uno inválido va a la DLQ sin detenerlo y los
// demás eventos de Compras no se consumen (escenario 8).
func TestCompras_NATS(t *testing.T) {
	a := nuevaAPI(t)
	b := nuevoBus(t, a.entorno, "compras")
	b.consumir(func(ctx context.Context) error { return natsapi.ConsumirCompras(ctx, b.jsCons, a.app, a.svc) })
	val, err := contratos.NuevoValidador("../../contratos/eventos")
	if err != nil {
		t.Fatal(err)
	}
	// Los ejemplos, con el producto y la empresa de la prueba.
	leer := func(nombre string) eventos.Event {
		t.Helper()
		ev := ejemplo(t, "compras/ejemplos/"+nombre)
		ev.ID, ev.TenantID = uuid.Must(uuid.NewV7()), tA
		d := data(t, ev)
		d["establecimientoId"], d["lineas"] = ref(tA, "EST"), []any{con(d["lineas"].([]any)[0].(obj), obj{"productoId": ref(tA, "LOT"), "unidadId": ref(tA, "LOT/CJ")})}
		if ev.Data, err = json.Marshal(d); err != nil {
			t.Fatal(err)
		}
		sobre, err := json.Marshal(ev)
		if err != nil {
			t.Fatal(err)
		}
		if err := val.Validar(ev.Type, sobre); err != nil {
			t.Fatalf("%s: %v", ev.Type, err)
		}
		return ev
	}
	ingreso, reversion, registrada, mala := leer("IngresoMercaderiaRegistrado"), leer("IngresoMercaderiaRevertido"), leer("IngresoMercaderiaRegistrado"), leer("IngresoMercaderiaRegistrado")
	registrada.Type = "pe.sisventas.compras.CompraRegistrada.v1"
	mala.Data = json.RawMessage(`{"compraId":"` + uuid.NewString() + `"}`)
	b.publicar(registrada)
	b.publicar(mala)
	b.esperar("DLQ", func() bool { return b.dlq(natsapi.DurableCompras) == 1 })
	comprobar(t, "registrada y sin recibir", a.ver(t, verStock), "")

	b.publicar(ingreso)
	b.publicar(ingreso)
	b.procesado(ingreso)
	comprobar(t, "ingresado", a.ver(t, verExistencias)+" "+a.ver(t, verLotes), "LOT 24/0 @3 v1 L-2027-01 24 2027-06-30 o1 activo v1")
	b.publicar(reversion)
	b.publicar(reversion)
	b.procesado(reversion)
	comprobar(t, "revertido", a.ver(t, verStock), "LOT 0/0")
	comprobar(t, "eventos", a.nombres(t, 0), "MovimientoInventarioRegistrado LoteActualizado StockActualizado MovimientoInventarioRegistrado LoteActualizado StockActualizado")
	if d := b.dlq(natsapi.DurableCompras); d != 1 {
		t.Errorf("%d eventos en la DLQ", d)
	}
	a.cuadrar(t)
}
