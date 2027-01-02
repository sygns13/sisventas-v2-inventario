// Transferencias (07-inventario T6; H-INV-06): salida e ingreso atómicos,
// lotes, costo y guía de remisión, con un productor falso de los eventos de
// Facturación.
package integracion_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sygns13/sisventas-v2-libs-go/datos"
	"github.com/sygns13/sisventas-v2-libs-go/eventos"
	"github.com/sygns13/sisventas-v2-libs-go/tenant"
	"github.com/sygns13/sisventas-v2-libs-go/testkit"

	natsapi "github.com/sygns13/sisventas-v2-inventario/internal/adaptadores/nats"
	"github.com/sygns13/sisventas-v2-inventario/internal/adaptadores/pg"
	"github.com/sygns13/sisventas-v2-inventario/internal/aplicacion"
	"github.com/sygns13/sisventas-v2-inventario/internal/contratos"
	"github.com/sygns13/sisventas-v2-inventario/internal/dominio"
)

const (
	verPorEst = `SELECT concat_ws(' ', s.codigo, p.codigo, trim_scale(e.fisico)::text || '/' || trim_scale(e.reservado)::text || COALESCE('@' || trim_scale(e.costo_promedio)::text, ''))
	               FROM existencias e JOIN r_productos p ON p.id = e.producto_id JOIN r_establecimientos s ON s.id = e.establecimiento_id`
	verLotesPorEst = `SELECT concat_ws(' ', s.codigo, l.codigo, trim_scale(l.fisico)::text, COALESCE(l.fecha_vencimiento::text, '-'), 'o' || l.orden, CASE WHEN l.activo THEN 'activo' ELSE 'inactivo' END)
	                    FROM lotes l JOIN r_establecimientos s ON s.id = l.establecimiento_id`
	verGuia = `SELECT concat_ws(' ', guia->>'estado', guia->>'serie', guia->>'numero', 'v' || (guia->>'version')) FROM documentos_movimiento WHERE guia IS NOT NULL`
)

func traslado(cambios ...obj) obj {
	d := obj{
		"fechaInicio": time.Now().AddDate(0, 0, 2).Format(time.DateOnly), "modalidad": "02", "vehiculo": obj{"placa": "ABC123"},
		"conductor":      obj{"tipoDocumento": "1", "numeroDocumento": "00000000", "nombres": " Conductor ", "apellidos": "De Prueba", "licencia": "Q00000000"},
		"pesoBrutoTotal": "48.50", "unidadPeso": "KGM",
	}
	for _, c := range cambios {
		d = con(d, c)
	}
	return d
}

func sinGuia() obj          { return obj{"requerida": false} }
func conGuia(cs ...obj) obj { return obj{"requerida": true, "datosTraslado": traslado(cs...)} }

func (a *api) transferir(t *testing.T, de, hacia string, guia obj, lineas ...obj) resp {
	return a.alta(t, tA, "/transferencias", obj{"origenId": ref(tA, de), "destinoId": ref(tA, hacia), "guia": guia, "lineas": lineas})
}

// ingresarEn como ingresar, en otro establecimiento.
func (a *api) ingresarEn(t *testing.T, est string, lineas ...obj) {
	t.Helper()
	a.alta(t, tA, "/movimientos", obj{"tipo": "INGRESO_LIBRE", "establecimientoId": ref(tA, est), "motivoCodigo": "STOCK_INICIAL", "lineas": lineas}).estado(201)
}

// lineasEvento resume la última TransferenciaRegistrada: "código unidad cantidad=base lote".
func (a *api) lineasEvento(t *testing.T) string {
	t.Helper()
	var out []string
	for _, l := range a.ultimo(t, "TransferenciaRegistrada").data["lineas"].([]any) {
		l := l.(obj)
		lote := "-"
		if l["loteId"] != nil {
			lote = a.ver(t, `SELECT codigo FROM lotes WHERE id = '`+l["loteId"].(string)+`'`)
		}
		out = append(out, fmt.Sprintf("%s %s %s=%s %s", l["codigo"], l["unidadSunat"], l["cantidad"], l["cantidadBase"], lote))
	}
	return strings.Join(out, " | ")
}

// Sin guía: un documento, dos movimientos por salida, al costo del origen, que
// recalcula el promedio del destino.
func TestTransferencia_SinGuia(t *testing.T) {
	a := nuevaAPI(t)
	a.ingresar(t, linea(tA, "SIN/UND", "30", "costoUnitario", "3"), linea(tA, "FRA/UND", "2")).estado(201)
	a.ingresarEn(t, "EST2", linea(tA, "SIN/UND", "12", "costoUnitario", "6"), linea(tA, "FRA/UND", "1", "costoUnitario", "8"))
	n := len(a.eventos(t))
	r := a.alta(t, tA, "/transferencias", obj{"origenId": ref(tA, "EST"), "destinoId": ref(tA, "EST2"), "guia": sinGuia(), "motivo": " reposición ",
		"lineas": []obj{linea(tA, "SIN/CJ", "1"), linea(tA, "FRA/UND", "1"), linea(tA, "SIN/UND", "12")}})
	// FRA no tiene costo en el origen: entra al promedio del destino.
	comprobar(t, "movimientos", r.movs(), "-12→18@3 -1→1 -12→6@3 12→24@3 1→2@8 12→36@3")
	d := r.json()
	comprobar(t, "documento", fmt.Sprint(d["tipo"], d["establecimientoId"], d["establecimientoDestinoId"], d["motivoCodigo"], d["motivo"], d["guia"]),
		fmt.Sprint("TRANSFERENCIA", ref(tA, "EST"), ref(tA, "EST2"), nil, "reposición", nil))
	comprobar(t, "existencias", a.ver(t, verPorEst), "EST2 FRA 2/0@8 | EST2 SIN 36/0@4 | EST FRA 1/0 | EST SIN 6/0@3")
	comprobar(t, "kardex", a.ver(t, `SELECT concat_ws(' ', m.tipo, s.codigo, p.codigo, trim_scale(m.cantidad_base), trim_scale(m.cantidad_origen) || 'x' || trim_scale(m.factor), d.creado_por, m.registrado_en = d.creado_en)
		FROM movimientos m JOIN documentos_movimiento d ON d.id = m.documento_id JOIN r_productos p ON p.id = m.producto_id JOIN r_establecimientos s ON s.id = m.establecimiento_id WHERE d.tipo = 'TRANSFERENCIA'`),
		"TRANSFERENCIA_INGRESO EST2 FRA 1 1x1 sub-almacenero t | TRANSFERENCIA_INGRESO EST2 SIN 12 12x1 sub-almacenero t | TRANSFERENCIA_INGRESO EST2 SIN 12 1x12 sub-almacenero t | "+
			"TRANSFERENCIA_SALIDA EST FRA -1 1x1 sub-almacenero t | TRANSFERENCIA_SALIDA EST SIN -12 12x1 sub-almacenero t | TRANSFERENCIA_SALIDA EST SIN -12 1x12 sub-almacenero t")
	comprobar(t, "eventos", a.nombres(t, n), "MovimientoInventarioRegistrado StockActualizado StockActualizado StockActualizado StockActualizado TransferenciaRegistrada")
	ev := a.ultimo(t, "TransferenciaRegistrada")
	if ev.agregado != d["id"] || ev.version != 1 || ev.data["requiereGuia"] != false || ev.data["datosTraslado"] != nil || ev.data["motivoTraslado"] != nil {
		t.Errorf("TransferenciaRegistrada: %s v%d %v", ev.agregado, ev.version, ev.data)
	}
	comprobar(t, "líneas", a.lineasEvento(t), "SIN BX 1=12 - | FRA NIU 1=1 - | SIN NIU 12=12 -")
	// El costo de reposición sale de las compras: esto no lo toca.
	comprobar(t, "reposición", a.ver(t, verReposicion), "")
	// Al bajar del mínimo en el origen, avisa (R601); el destino sube y no.
	n = len(a.eventos(t))
	a.transferir(t, "EST", "EST2", sinGuia(), linea(tA, "SIN/UND", "2")).estado(201)
	comprobar(t, "mínimo", a.nombres(t, n), "MovimientoInventarioRegistrado StockActualizado StockBajoMinimo StockActualizado TransferenciaRegistrada")
	if e := a.ultimo(t, "StockBajoMinimo"); e.data["establecimientoId"] != ref(tA, "EST") {
		t.Errorf("StockBajoMinimo: %v", e.data)
	}
	a.cuadrar(t)
}

// Los lotes conservan código y vencimiento en el destino (R626).
func TestTransferencia_Lotes(t *testing.T) {
	a := nuevaAPI(t)
	a.lote(t, "TARDE", "10", "2099-06-01")
	a.lote(t, "PRONTO", "5", "2099-01-01")
	a.lote(t, "Sin-Fecha", "4", nil)
	vencido := a.lote(t, "VENCIDO", "9", "2020-01-01")
	// Sin loteId: FEFO sin los vencidos (R275). La línea va entera en el evento.
	comprobar(t, "reparto", a.transferir(t, "EST", "EST2", sinGuia(), linea(tA, "LOT/CJ", "0.5"), linea(tA, "LOT/UND", "2")).movs(),
		"-5→23 -1→22 -2→20 5→5 1→6 2→8")
	comprobar(t, "evento", a.lineasEvento(t), "LOT BX 0.5=6 - | LOT NIU 2=2 TARDE")
	comprobar(t, "lotes", a.ver(t, verLotesPorEst), "EST2 PRONTO 5 2099-01-01 o1 activo | EST2 TARDE 3 2099-06-01 o1 activo | "+
		"EST PRONTO 0 2099-01-01 o1 activo | EST Sin-Fecha 4 - o1 activo | EST TARDE 7 2099-06-01 o1 activo | EST VENCIDO 9 2020-01-01 o1 activo")

	// Vencido: ni indicándolo (INV-R4).
	a.transferir(t, "EST", "EST2", sinGuia(), linea(tA, "LOT/UND", "1", "loteId", vencido)).errores("lineas[0].loteId")
	if m := a.transferir(t, "EST", "EST2", sinGuia(), linea(tA, "LOT/UND", "12")).errores("lineas[0].disponible"); !strings.Contains(m, "Solo hay 11 UND disponibles en lotes sin vencer") {
		t.Errorf("mensaje: %s", m)
	}
	// Un lote del destino no sale del origen.
	enDestino := a.ver(t, `SELECT id::text FROM lotes WHERE codigo = 'TARDE' AND establecimiento_id = '`+ref(tA, "EST2")+`'`)
	a.transferir(t, "EST", "EST2", sinGuia(), linea(tA, "LOT/UND", "1", "loteId", enDestino)).errores("lineas[0].loteId")

	// El mismo código con otro vencimiento: 422, sin efectos.
	tarde := a.ver(t, `SELECT id::text FROM lotes WHERE codigo = 'TARDE' AND establecimiento_id = '`+ref(tA, "EST")+`'`)
	a.sql(t, tA, `UPDATE lotes SET fecha_vencimiento = '2099-07-01', codigo = 'tarde' WHERE id = $1`, enDestino)
	antes, n := a.ver(t, verPorEst)+a.ver(t, verLotesPorEst), len(a.eventos(t))
	if m := a.transferir(t, "EST", "EST2", sinGuia(), linea(tA, "LOT/UND", "1", "loteId", tarde)).errores("lineas[0].loteId"); !strings.Contains(m, "vence el 2099-07-01, no el 2099-06-01") {
		t.Errorf("mensaje: %s", m)
	}
	comprobar(t, "sin efectos", a.ver(t, verPorEst)+a.ver(t, verLotesPorEst)+a.nombres(t, n), antes)
	// Sin fecha en el destino, toma la del origen; inactivo, se reactiva (R603).
	a.sql(t, tA, `UPDATE lotes SET fecha_vencimiento = NULL WHERE id = $1`, enDestino)
	a.alta(t, tA, "/movimientos", obj{"tipo": "RETIRO", "establecimientoId": ref(tA, "EST2"), "motivoCodigo": "MERMA", "lineas": []obj{linea(tA, "LOT/UND", "3", "loteId", enDestino)}}).estado(201)
	a.sql(t, tA, `UPDATE lotes SET activo = false WHERE id = $1`, enDestino)
	a.transferir(t, "EST", "EST2", sinGuia(), linea(tA, "LOT/UND", "1", "loteId", tarde), linea(tA, "LOT/UND", "2", "loteId", tarde)).estado(201)
	comprobar(t, "toma la fecha", a.ver(t, verLotesPorEst+` WHERE l.id = '`+enDestino+`'`), "EST2 tarde 3 2099-06-01 o1 activo")
	a.cuadrar(t)
}

// Si algo no alcanza no se registra nada, ni siquiera la existencia del destino.
func TestTransferencia_SinDisponible(t *testing.T) {
	a := nuevaAPI(t)
	a.ingresar(t, linea(tA, "SIN/UND", "10"), linea(tA, "LOT/UND", "5", "loteNuevo", obj{"codigo": "L-1"})).estado(201)
	a.sql(t, tA, "UPDATE existencias SET reservado = 4 WHERE producto_id = $1", ref(tA, "SIN")) // INV-R6
	antes, n := a.ver(t, verPorEst), len(a.eventos(t))
	if m := a.transferir(t, "EST", "EST2", conGuia(), linea(tA, "LOT/UND", "5"), linea(tA, "SIN/UND", "7")).errores("lineas[1].disponible"); !strings.Contains(m, "Solo hay 6 UND disponibles") {
		t.Errorf("mensaje: %s", m)
	}
	a.transferir(t, "EST", "EST2", sinGuia(), linea(tA, "SIN/UND", "4"), linea(tA, "SIN/UND", "3")).errores("lineas[1].disponible")
	a.transferir(t, "EST2", "EST", sinGuia(), linea(tA, "SIN/UND", "1"), linea(tA, "FRA/UND", "1")).errores("lineas[0].disponible", "lineas[1].disponible")
	comprobar(t, "sin efectos", a.ver(t, verPorEst), antes)
	comprobar(t, "sin documentos ni eventos", a.ver(t, `SELECT tipo FROM documentos_movimiento`)+a.nombres(t, n), "INGRESO_LIBRE")
	comprobar(t, "todo lo disponible", a.transferir(t, "EST", "EST2", sinGuia(), linea(tA, "SIN/UND", "6")).movs(), "-6→4 6→6")
	a.cuadrar(t)
}

// R175: el origen o el destino pueden estar inactivos.
func TestTransferencia_EstablecimientosYValidaciones(t *testing.T) {
	a := nuevaAPI(t)
	a.ingresar(t, linea(tA, "SIN/UND", "10")).estado(201)
	uno := linea(tA, "SIN/UND", "1")
	comprobar(t, "hacia uno inactivo", a.transferir(t, "EST", "CERRADO", sinGuia(), linea(tA, "SIN/UND", "4")).movs(), "-4→6 4→4")
	comprobar(t, "desde uno inactivo", a.transferir(t, "CERRADO", "EST2", sinGuia(), linea(tA, "SIN/UND", "4")).movs(), "-4→0 4→4")

	a.transferir(t, "EST", "EST", sinGuia(), uno).errores("destinoId")
	a.alta(t, tA, "/transferencias", obj{"origenId": ref(tB, "EST"), "destinoId": uuid.NewString(), "guia": sinGuia(), "lineas": []obj{uno}}).errores("origenId", "destinoId")
	a.transferir(t, "EST", "EST2", sinGuia()).errores("lineas")
	a.transferir(t, "EST", "EST2", sinGuia(), linea(tA, "SIN/UND", "0"), linea(tB, "SIN/UND", "x")).errores("lineas[0].cantidad", "lineas[1].cantidad")
	a.transferir(t, "EST", "EST2", sinGuia(), linea(tB, "SIN/UND", "1"), linea(tA, "SIN/UND", "1", "loteId", uuid.NewString())).errores("lineas[0].productoId", "lineas[1].loteId")
	a.transferir(t, "EST", "EST2", sinGuia(), linea(tA, "SIN/UND", "1", "costoUnitario", "2")).errores("costoUnitario")
	a.alta(t, tA, "/transferencias", obj{"origenId": ref(tA, "EST"), "destinoId": ref(tA, "EST2"), "guia": sinGuia(), "motivo": strings.Repeat("x", 301), "lineas": []obj{uno}}).errores("motivo")
	// El tope de numeric(18,6) en el destino.
	a.ingresarEn(t, "EST2", linea(tA, "SIN/UND", "999999999995.999999"))
	a.transferir(t, "EST", "EST2", sinGuia(), uno).errores("lineas[0].cantidad")

	// Un reintento no transfiere dos veces.
	cuerpo := obj{"origenId": ref(tA, "EST"), "destinoId": ref(tA, "CERRADO"), "guia": sinGuia(), "lineas": []obj{uno}}
	pedir := func() string {
		return a.llamar(t, http.MethodPost, "/transferencias", a.token(tA), cuerpo, "Idempotency-Key", "k-1").estado(201).Body.String()
	}
	if r1, r2 := pedir(), pedir(); r1 != r2 {
		t.Errorf("la repetición no devuelve la original:\n%s\n%s", r1, r2)
	}
	comprobar(t, "una vez", a.ver(t, verPorEst), "CERRADO SIN 1/0 | EST2 SIN 999999999999.999999/0 | EST SIN 5/0")

	a.sql(t, tA, `UPDATE estado_tenant SET estado = 'APAGADO', modulo_on = false`)
	a.transferir(t, "EST", "EST2", sinGuia(), uno).estado(409)
	a.sql(t, tA, `UPDATE estado_tenant SET estado = 'INICIALIZANDO', modulo_on = true`) // R602
	a.transferir(t, "EST", "CERRADO", sinGuia(), uno).estado(201)
	a.cuadrar(t)
}

// El tope de movimientos cuenta los de los dos establecimientos.
func TestTransferencia_DocumentoMaximo(t *testing.T) {
	a := nuevaAPI(t)
	for d := range 2 {
		var ls []obj
		for i := range 376 {
			ls = append(ls, linea(tA, "LOT/UND", "1", "loteNuevo", obj{"codigo": fmt.Sprintf("L-%d-%d", d, i)}))
		}
		a.ingresar(t, ls...).estado(201)
	}
	a.transferir(t, "EST", "EST2", sinGuia(), linea(tA, "LOT/UND", "751")).errores("lineas")
	if n := len(a.transferir(t, "EST", "EST2", sinGuia(), linea(tA, "LOT/UND", "750")).estado(201).json()["movimientos"].([]any)); n != 1500 {
		t.Errorf("%d movimientos", n)
	}
	a.cuadrar(t)
}

// Con guía: queda PENDIENTE y el evento lleva todo lo que Facturación necesita
// para la GRE (11 H-FAC-06), con los datos ya limpios.
func TestTransferencia_ConGuia(t *testing.T) {
	a := nuevaAPI(t)
	a.sql(t, tA, `UPDATE r_establecimientos SET codigo_sunat = '0001', direccion = 'Jr. 2', ubigeo = '150101' WHERE codigo = 'EST2'`)
	a.ingresar(t, linea(tA, "SIN/UND", "30")).estado(201)
	hoy := string(dominio.FechaLima(time.Now()))
	r := a.transferir(t, "EST", "EST2", conGuia(obj{"fechaInicio": hoy}), linea(tA, "SIN/CJ", "2")).estado(201).json()
	comprobar(t, "respuesta", fmt.Sprint(r["guia"]), fmt.Sprint(obj{"estado": "PENDIENTE", "serie": nil, "numero": nil}))
	comprobar(t, "guardada", a.ver(t, verGuia), "PENDIENTE v0")
	d := a.ultimo(t, "TransferenciaRegistrada").data
	quiere := obj{
		"transferenciaId": r["id"], "requiereGuia": true, "motivoTraslado": "04",
		"origen":  obj{"establecimientoId": ref(tA, "EST"), "codigoSunat": "0000", "nombre": "EST", "direccion": "Av. 1", "ubigeo": "020101"},
		"destino": obj{"establecimientoId": ref(tA, "EST2"), "codigoSunat": "0001", "nombre": "EST2", "direccion": "Jr. 2", "ubigeo": "150101"},
		"lineas":  []any{obj{"productoId": ref(tA, "SIN"), "codigo": "SIN", "descripcion": "SIN", "unidadSunat": "BX", "cantidad": "2", "cantidadBase": "24", "loteId": nil}},
		"datosTraslado": obj{"fechaInicio": hoy, "modalidad": "02", "vehiculo": obj{"placa": "ABC123"}, "pesoBrutoTotal": "48.5", "unidadPeso": "KGM",
			"conductor": obj{"tipoDocumento": "1", "numeroDocumento": "00000000", "nombres": "Conductor", "apellidos": "De Prueba", "licencia": "Q00000000"}},
	}
	comprobar(t, "evento", fmt.Sprint(d), fmt.Sprint(quiere))
	publico := obj{"modalidad": "01", "vehiculo": nil, "conductor": nil, "transportista": obj{"ruc": "20100047218", "razonSocial": "Transportes S.A.C."}}
	a.transferir(t, "EST", "EST2", conGuia(publico), linea(tA, "SIN/UND", "1")).estado(201)
	comprobar(t, "transporte público", fmt.Sprint(a.ultimo(t, "TransferenciaRegistrada").data["datosTraslado"].(obj)["transportista"]), fmt.Sprint(publico["transportista"]))

	const dt = "guia.datosTraslado."
	antes, n := a.ver(t, verPorEst), len(a.eventos(t))
	for _, c := range []struct {
		guia   obj
		campos []string
	}{
		{conGuia(obj{"fechaInicio": time.Now().AddDate(0, 0, -2).Format(time.DateOnly)}), []string{dt + "fechaInicio"}},
		{obj{"requerida": true}, []string{"guia.datosTraslado"}},
		{obj{"requerida": false, "datosTraslado": traslado()}, []string{"guia.datosTraslado"}},
		{obj{}, []string{"guia.requerida"}},
		{nil, []string{"guia"}},
		{conGuia(obj{"modalidad": "01"}), []string{dt + "transportista"}},
	} {
		a.transferir(t, "EST", "EST2", c.guia, linea(tA, "SIN/UND", "1")).errores(c.campos...)
	}
	// La empresa no factura electrónicamente: sin guía sí se puede.
	a.sql(t, tA, `UPDATE estado_tenant SET facturacion_on = false`)
	a.transferir(t, "EST", "EST2", conGuia(), linea(tA, "SIN/UND", "1")).errores("guia.requerida")
	comprobar(t, "sin efectos", a.ver(t, verPorEst)+a.nombres(t, n), antes)
	a.transferir(t, "EST", "EST2", sinGuia(), linea(tA, "SIN/UND", "1")).estado(201)
	a.sql(t, tA, `UPDATE estado_tenant SET facturacion_on = true`)
	a.transferir(t, "EST", "EST2", conGuia(), linea(tA, "SIN/UND", "1")).estado(201)
	a.cuadrar(t)
}

// guiaDe una transferencia, como la publica Facturación.
func guiaDe(guia uuid.UUID, transferencia any, estado string) obj {
	return obj{"guiaId": guia, "origenTipo": "TRANSFERENCIA", "origenId": transferencia, "serie": "T001", "numero": 12, "estado": estado}
}

// La guía se refleja en la transferencia, sin tocar el stock ni publicar nada.
func TestTransferencia_EstadoDeLaGuia(t *testing.T) {
	a := nuevaAPI(t)
	guias := natsapi.Guias(a.svc)
	a.ingresar(t, linea(tA, "SIN/UND", "30")).estado(201)
	sinG := a.transferir(t, "EST", "EST2", sinGuia(), linea(tA, "SIN/UND", "1")).estado(201).json()["id"]
	id := a.transferir(t, "EST", "EST2", conGuia(), linea(tA, "SIN/UND", "1")).estado(201).json()["id"]
	antes, n := a.ver(t, verPorEst), len(a.eventos(t))
	g := nuevaVenta()
	emitir := func(tipo string, version int64, d obj) error {
		return aplicarEvento(t.Context(), a.app, guias, tipo, g, version, d)
	}
	a.sql(t, tA, `UPDATE estado_tenant SET estado = 'APAGADO', modulo_on = false`) // no toca el stock: se aplica igual
	for i, p := range []struct {
		tipo, estado string
		version      int64
		espera       string
	}{
		{natsapi.TipoGuiaEmitida, "FIRMADO", 1, "PENDIENTE T001 12 v1"},
		{natsapi.TipoGuiaEstadoCambiado, "RECHAZADO", 3, "RECHAZADA T001 12 v3"},
		{natsapi.TipoGuiaEstadoCambiado, "ENVIADO", 2, "RECHAZADA T001 12 v3"},   // en desorden
		{natsapi.TipoGuiaEstadoCambiado, "RECHAZADO", 3, "RECHAZADA T001 12 v3"}, // repetido
		{natsapi.TipoGuiaEstadoCambiado, "ENVIADO", 4, "PENDIENTE T001 12 v4"},   // corregida y reenviada
		{natsapi.TipoGuiaEstadoCambiado, "OBSERVADO", 5, "ACEPTADA T001 12 v5"},
		{natsapi.TipoGuiaEstadoCambiado, "ACEPTADO", 6, "ACEPTADA T001 12 v6"},
	} {
		if err := emitir(p.tipo, p.version, guiaDe(g, id, p.estado)); err != nil {
			t.Fatalf("%d %s: %v", i, p.estado, err)
		}
		comprobar(t, fmt.Sprintf("%d %s", i, p.estado), a.ver(t, verGuia), p.espera)
	}
	comprobar(t, "conserva los datos de traslado", a.ver(t, `SELECT guia->'datosTraslado'->'vehiculo'->>'placa' FROM documentos_movimiento WHERE guia IS NOT NULL`), "ABC123")
	// La guía de una venta es de Ventas.
	if err := emitir(natsapi.TipoGuiaEmitida, 9, con(guiaDe(g, id, "RECHAZADO"), obj{"origenTipo": "VENTA"})); err != nil {
		t.Error(err)
	}
	// Lo que no mejora con reintentos va a la DLQ.
	buena := guiaDe(g, id, "RECHAZADO")
	for nombre, d := range map[string]obj{
		"transferencia desconocida": con(buena, obj{"origenId": uuid.NewString()}), "transferencia sin guía": con(buena, obj{"origenId": sinG}),
		"otra guía": con(buena, obj{"guiaId": uuid.NewString()}), "estado": con(buena, obj{"estado": "X"}), "serie": con(buena, obj{"serie": "F001"}),
		"número": con(buena, obj{"numero": 0}), "sin guiaId": sin(buena, "guiaId"), "origen": con(buena, obj{"origenTipo": "X"}), "tipo de dato": con(buena, obj{"numero": "1"}),
	} {
		if err := emitir(natsapi.TipoGuiaEstadoCambiado, 9, d); !permanente(err) {
			t.Errorf("%s: %v", nombre, err)
		}
	}
	if err := emitir("pe.sisventas.facturacion.ComprobanteFirmado.v1", 9, buena); !permanente(err) {
		t.Errorf("tipo ajeno: %v", err)
	}
	comprobar(t, "sigue igual", a.ver(t, verGuia), "ACEPTADA T001 12 v6")
	comprobar(t, "stock y eventos", a.ver(t, verPorEst)+a.nombres(t, n), antes)
}

// sinReintentos: como pg.Repositorio, pero un deadlock es un error.
type sinReintentos struct{ pool *pgxpool.Pool }

func (r sinReintentos) EnTx(ctx context.Context, fn func(tx aplicacion.Tx) error) error {
	tid, _ := tenant.From(ctx)
	return datos.InTenantTx(ctx, r.pool, func(tx pgx.Tx) error { return pg.EnTxDeEvento(ctx, tx, tid, fn) })
}

// INV-NF3: transferencias cruzadas con las líneas en orden inverso, a la vez
// que retiros y ventas, sin deadlocks ni negativos.
func TestTransferencia_SinDeadlocks(t *testing.T) {
	a := montarAPI(t)
	pool := testkit.Pool(t, a.bd.App+"&pool_max_conns=40")
	svc := aplicacion.NuevoServicio(sinReintentos{pool}, time.Minute)
	for _, est := range []string{"EST", "EST2"} {
		a.ingresarEn(t, est, linea(tA, "SIN/UND", "20"), linea(tA, "FRA/UND", "20"),
			linea(tA, "LOT/UND", "10", "loteNuevo", obj{"codigo": "L-1"}), linea(tA, "LOT/UND", "10", "loteNuevo", obj{"codigo": est, "fechaVencimiento": "2099-01-01"}))
	}
	id := func(n string) uuid.UUID { return uuid.MustParse(ref(tA, n)) }
	ls := []aplicacion.LineaMovimiento{}
	for _, p := range []string{"SIN", "LOT", "FRA"} {
		ls = append(ls, aplicacion.LineaMovimiento{ProductoID: id(p), ProductoUnidadID: id(p + "/UND"), Cantidad: "3"})
	}
	ctx := tenant.With(t.Context(), tA)
	admisible := func(err error) {
		if _, ok := errors.AsType[*dominio.ErrValidacion](err); err != nil && !ok {
			t.Error(err)
		}
	}
	var wg sync.WaitGroup
	for i := range 24 {
		wg.Go(func() {
			mias, de, hacia := slices.Clone(ls), "EST", "EST2"
			if i%2 == 1 {
				de, hacia = hacia, de
			}
			if i/2%2 == 1 {
				slices.Reverse(mias)
			}
			for range 8 {
				_, err := svc.RegistrarTransferencia(ctx, subTodos, aplicacion.DatosTransferencia{OrigenID: id(de), DestinoID: id(hacia), Lineas: mias})
				admisible(err)
			}
		})
	}
	for i := range 8 {
		wg.Go(func() {
			for range 4 {
				_, err := svc.RegistrarMovimiento(ctx, subTodos, aplicacion.DatosMovimiento{Tipo: dominio.Retiro, EstablecimientoID: id([]string{"EST", "EST2"}[i%2]), MotivoCodigo: "MERMA",
					Lineas: []aplicacion.LineaMovimiento{{ProductoID: id("LOT"), ProductoUnidadID: id("LOT/UND"), Cantidad: "1"}, {ProductoID: id("SIN"), ProductoUnidadID: id("SIN/UND"), Cantidad: "1"}}})
				admisible(err)
				v := nuevaVenta()
				if err := aplicarEvento(ctx, pool, a.ventas, natsapi.TipoVentaPorConfirmar, v, 1, con(datosVenta([]obj{lineaVenta("1", "FRA/UND", 1), lineaVenta("2", "LOT/UND", 1)}), obj{"ventaId": v})); err != nil {
					t.Error(err)
				}
			}
		})
	}
	wg.Wait()
	if n := a.ver(t, `SELECT (count(*) > 20)::text FROM documentos_movimiento WHERE tipo = 'TRANSFERENCIA'`); n != "true" {
		t.Error("casi ninguna transferencia se registró")
	}
	comprobar(t, "nada se crea ni se pierde", a.ver(t, `SELECT p.codigo || ' ' || (sum(e.fisico) = 40 + COALESCE((SELECT sum(m.cantidad_base) FROM movimientos m WHERE m.producto_id = p.id AND m.tipo = 'RETIRO'), 0))::text
		FROM existencias e JOIN r_productos p ON p.id = e.producto_id GROUP BY p.id, p.codigo`), "FRA true | LOT true | SIN true")
	a.cuadrarVentas(t)
}

// Por NATS, con el consumidor real y los ejemplos del contrato.
func TestGuias_NATS(t *testing.T) {
	a := nuevaAPI(t)
	b := nuevoBus(t, a.entorno, "facturacion")
	b.consumir(func(ctx context.Context) error { return natsapi.ConsumirFacturacion(ctx, b.jsCons, a.app, a.svc) })
	val, err := contratos.NuevoValidador("../../contratos/eventos")
	if err != nil {
		t.Fatal(err)
	}
	a.ingresar(t, linea(tA, "SIN/UND", "3")).estado(201)
	id := a.transferir(t, "EST", "EST2", conGuia(), linea(tA, "SIN/UND", "1")).estado(201).json()["id"]
	leer := func(nombre string) eventos.Event {
		t.Helper()
		ev := ejemplo(t, "facturacion/ejemplos/"+nombre)
		ev.ID, ev.TenantID = uuid.Must(uuid.NewV7()), tA
		if ev.Data, err = json.Marshal(con(data(t, ev), obj{"origenId": id})); err != nil {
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
	emitida, aceptada, mala := leer("GuiaRemisionEmitida"), leer("GuiaRemisionEstadoCambiado"), leer("GuiaRemisionEmitida")
	mala.Data = json.RawMessage(`{"origenTipo":"TRANSFERENCIA"}`)
	b.publicar(mala)
	b.publicar(emitida)
	b.procesado(emitida)
	comprobar(t, "emitida", a.ver(t, verGuia), "PENDIENTE T001 12 v1")
	b.publicar(aceptada)
	b.publicar(aceptada)
	b.procesado(aceptada)
	comprobar(t, "aceptada", a.ver(t, verGuia), "ACEPTADA T001 12 v3")
	b.esperar("DLQ", func() bool { return b.dlq(natsapi.DurableFacturacion) == 1 })
}
