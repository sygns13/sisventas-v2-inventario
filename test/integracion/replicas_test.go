// Réplicas de Catálogo y Organización (07-inventario T2, H-INV-10): NATS →
// inbox → r_* y estado_tenant, con los consumidores reales y los ejemplos de
// los contratos.
package integracion_test

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sygns13/sisventas-v2-libs-go/eventos"
	"github.com/sygns13/sisventas-v2-libs-go/tenant"
	"github.com/sygns13/sisventas-v2-libs-go/testkit"

	natsapi "github.com/sygns13/sisventas-v2-inventario/internal/adaptadores/nats"
)

type obj = map[string]any

// ejemplo lee el evento de ejemplo del contrato.
func ejemplo(t *testing.T, ruta string) eventos.Event {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("../../contratos/eventos", ruta+".v1.json"))
	if err != nil {
		t.Fatal(err)
	}
	var e eventos.Event
	if err := json.Unmarshal(b, &e); err != nil {
		t.Fatal(err)
	}
	return e
}

func data(t *testing.T, e eventos.Event) obj {
	t.Helper()
	var d obj
	if err := e.Decode(&d); err != nil {
		t.Fatal(err)
	}
	return d
}

func con(o obj, cambios obj) obj {
	o = maps.Clone(o)
	maps.Copy(o, cambios)
	return o
}

func sin(o obj, claves ...string) obj {
	o = maps.Clone(o)
	for _, k := range claves {
		delete(o, k)
	}
	return o
}

// aplicar corre el handler directamente, en una tx del tenant del evento.
func (e entorno) aplicar(t *testing.T, tid uuid.UUID, tipo string, d any) error {
	t.Helper()
	ev, err := eventos.Nuevo(tipo, tid, 1, d)
	if err != nil {
		t.Fatal(err)
	}
	ev.TenantID = tid
	h := natsapi.Catalogo
	if s, _ := eventos.SubjectNATS(tipo); len(s) > 16 && s[:16] == "sv.organizacion." {
		h = natsapi.Organizacion
	}
	ctx := tenant.With(t.Context(), tid) // como eventos.Consume
	return e.enTenant(ctx, tid, func(tx pgx.Tx) error { return h(ctx, tx, ev) })
}

func (e entorno) texto(t *testing.T, tid uuid.UUID, consulta string) string {
	t.Helper()
	var s string
	if err := e.enTenant(t.Context(), tid, func(tx pgx.Tx) error {
		return tx.QueryRow(t.Context(), "SELECT COALESCE(string_agg(f, ' | ' ORDER BY f), '') FROM ("+consulta+") AS c(f)").Scan(&s)
	}); err != nil {
		t.Fatal(err)
	}
	return s
}

const (
	verProductos = `SELECT concat_ws('/', p.codigo, p.version, p.activo::text, p.controla_lotes::text, COALESCE(p.stock_minimo::float::text, '-'),
	                  (SELECT string_agg(abreviatura || ':' || codigo_sunat || ':' || factor::float || CASE WHEN es_base THEN '*' ELSE '' END, ',' ORDER BY factor)
	                     FROM r_producto_unidades u WHERE u.producto_id = p.id)) FROM r_productos p`
	verEstablecimientos = `SELECT concat_ws('/', codigo, codigo_sunat, nombre, ubigeo, es_almacen::text, activo::text, version) FROM r_establecimientos`
	verUsuarios         = `SELECT concat_ws('/', todos_establecimientos::text, activo::text, version,
	                         (SELECT string_agg(right(establecimiento_id::text, 12), ',' ORDER BY establecimiento_id) FROM r_usuario_establecimientos e WHERE e.usuario_id = u.usuario_id)) FROM r_usuarios u`
	verEstado = `SELECT concat_ws('/', estado, modulo_on::text, version, modulo_version) FROM estado_tenant`
)

func comprobar(t *testing.T, que, fue, espera string) {
	t.Helper()
	if fue != espera {
		t.Fatalf("%s:\n  fue      %s\n  esperado %s", que, fue, espera)
	}
}

// bus: un NATS propio con los streams pedidos y consumidores del servicio.
type bus struct {
	entorno
	t             *testing.T
	jsPub, jsCons jetstream.JetStream
}

func nuevoBus(t *testing.T, e entorno, streams ...string) bus {
	t.Helper()
	nats := testkit.NATS(t)
	b := bus{entorno: e, t: t}
	_, b.jsPub = nats.Conectar(t)
	_, b.jsCons = nats.Conectar(t)
	testkit.CrearStreams(t, b.jsPub, streams...)
	return b
}

// consumir corre fn hasta el fin de la prueba; un error suyo la hace fallar.
func (b bus) consumir(fn func(ctx context.Context) error) {
	ctx, cancel := context.WithCancel(b.t.Context())
	fin := make(chan error, 1)
	go func() { fin <- fn(ctx) }()
	b.t.Cleanup(func() {
		cancel()
		if err := <-fin; err != nil {
			b.t.Errorf("consumidor: %v", err)
		}
	})
}

// publicar sin Nats-Msg-Id: la repetición llega al consumidor y la descarta la
// inbox.
func (b bus) publicar(ev eventos.Event) {
	b.t.Helper()
	cuerpo, err := json.Marshal(ev)
	if err != nil {
		b.t.Fatal(err)
	}
	subj, err := eventos.SubjectNATS(ev.Type)
	if err != nil {
		b.t.Fatal(err)
	}
	if _, err := b.jsPub.Publish(b.t.Context(), subj, cuerpo); err != nil {
		b.t.Fatal(err)
	}
}

func (b bus) esperar(que string, listo func() bool) {
	b.t.Helper()
	for lim := time.Now().Add(20 * time.Second); !listo(); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(lim) {
			b.t.Fatalf("sin terminar: %s", que)
		}
	}
}

func (b bus) procesado(ev eventos.Event) {
	b.t.Helper()
	b.esperar(ev.Type, func() bool {
		return b.texto(b.t, ev.TenantID, "SELECT event_id::text FROM inbox WHERE event_id = '"+ev.ID.String()+"'") != ""
	})
}

func (b bus) dlq(durable string) uint64 {
	s, err := b.jsPub.Stream(b.t.Context(), "DLQ")
	if err != nil {
		b.t.Fatal(err)
	}
	i, err := s.Info(b.t.Context(), jetstream.WithSubjectFilter(eventos.SubjectDLQ(durable)))
	if err != nil {
		b.t.Fatal(err)
	}
	return i.State.Subjects[eventos.SubjectDLQ(durable)]
}

// Las réplicas se llenan desde los snapshots por NATS; repetidos, desordenados
// o inválidos no las dañan.
func TestReplicas_NATS(t *testing.T) {
	e := nuevoEntorno(t)
	b := nuevoBus(t, e, "organizacion", "catalogo")
	b.consumir(func(ctx context.Context) error { return natsapi.ConsumirOrganizacion(ctx, b.jsCons, e.app) })
	b.consumir(func(ctx context.Context) error { return natsapi.ConsumirCatalogo(ctx, b.jsCons, e.app) })

	org, cat := ejemplo(t, "organizacion/ejemplos/OrganizacionSnapshot"), ejemplo(t, "catalogo/ejemplos/CatalogoSnapshot")
	tid := cat.TenantID
	const (
		productos = "CER-620/1/true/true/-/UND:NIU:1* | PAP-A4-75/3/true/false/20/PQT:PK:1*,CJ10:BX:10"
		ests      = "A01/0001/Almacén Norte/020101/true/true/3 | P01/0000/Principal/020101/true/true/1"
	)
	b.publicar(org)
	b.publicar(cat)
	b.procesado(org)
	b.procesado(cat)
	comprobar(t, "productos", e.texto(t, tid, verProductos), productos)
	comprobar(t, "establecimientos", e.texto(t, tid, verEstablecimientos), ests)
	comprobar(t, "estado", e.texto(t, tid, verEstado), "INICIALIZANDO/true/1/1")
	comprobar(t, "usuarios", e.texto(t, tid, verUsuarios), "false/true/1/0000000a0000")

	// El mismo evento otra vez, uno anterior (v1) y otro snapshot igual: nada cambia.
	b.publicar(cat)
	viejo := ejemplo(t, "catalogo/ejemplos/ProductoRegistrado")
	b.publicar(viejo)
	otro := cat
	otro.ID = uuid.Must(uuid.NewV7())
	b.publicar(otro)
	b.procesado(viejo)
	b.procesado(otro)
	comprobar(t, "productos tras repetir", e.texto(t, tid, verProductos), productos)

	// Un evento inválido va a la DLQ sin reintentos y el consumidor sigue.
	malo := viejo
	malo.ID, malo.Data = uuid.Must(uuid.NewV7()), json.RawMessage(`{"id": "x"}`)
	b.publicar(malo)
	maloOrg := ejemplo(t, "organizacion/ejemplos/EstablecimientoActualizado")
	maloOrg.ID, maloOrg.Data = uuid.Must(uuid.NewV7()), json.RawMessage(`{}`)
	b.publicar(maloOrg)
	b.esperar("DLQ", func() bool { return b.dlq(natsapi.DurableCatalogo) == 1 && b.dlq(natsapi.DurableOrganizacion) == 1 })
	mod := ejemplo(t, "organizacion/ejemplos/ModulosEmpresaActualizados")
	b.publicar(mod)
	b.procesado(mod)
	comprobar(t, "estado tras el evento", e.texto(t, tid, verEstado), "INICIALIZANDO/true/1/3")

	// Los tres eventos de usuario, en desorden: queda el último.
	reg, act, des := ejemplo(t, "organizacion/ejemplos/UsuarioEmpresaRegistrado"), ejemplo(t, "organizacion/ejemplos/UsuarioEmpresaActualizado"), ejemplo(t, "organizacion/ejemplos/UsuarioEmpresaDesactivado")
	for _, ev := range []eventos.Event{des, act, reg, des} {
		b.publicar(ev)
	}
	b.procesado(reg)
	comprobar(t, "usuarios tras los eventos", e.texto(t, tid, verUsuarios), "false/false/3/0000000a0000")

	// Otra empresa no ve nada.
	for _, v := range []string{verProductos, verEstablecimientos, verEstado, verUsuarios} {
		comprobar(t, "otra empresa", e.texto(t, testkit.TenantB, v), "")
	}
}

// Solo aplica una versión mayor, y entonces reemplaza todo el producto con sus unidades.
func TestReplicas_Versiones(t *testing.T) {
	e := nuevoEntorno(t)
	tid := testkit.TenantA
	p := data(t, ejemplo(t, "catalogo/ejemplos/ProductoDadoDeBaja")) // v3, dos unidades
	us := p["unidades"].([]any)
	caja := con(us[1].(obj), obj{"factor": "12"})
	est := data(t, ejemplo(t, "organizacion/ejemplos/EstablecimientoActualizado")) // v3
	for _, c := range []struct {
		tipo, ver, espera string
		d                 obj
	}{
		{natsapi.TipoProductoBaja, verProductos, "PAP-A4-75/3/false/false/20/PQT:PK:1*,CJ10:BX:10", p},
		{natsapi.TipoProductoActualizado, verProductos, "PAP-A4-75/3/false/false/20/PQT:PK:1*,CJ10:BX:10", con(p, obj{"version": 3, "codigo": "MISMA"})},
		{natsapi.TipoProductoActualizado, verProductos, "PAP-A4-75/3/false/false/20/PQT:PK:1*,CJ10:BX:10", con(p, obj{"version": 2, "codigo": "VIEJA", "unidades": us[:1]})},
		{natsapi.TipoProductoActualizado, verProductos, "PAP/5/true/true/-/PQT:PK:1*,CJ10:BX:12",
			con(p, obj{"version": 5, "codigo": "PAP", "activo": true, "controlaLotes": true, "stockMinimo": nil, "unidades": []any{us[0], caja}})},
		{natsapi.TipoCatalogoSnapshot, verProductos, "PAP/6/true/false/0.5/PQT:PK:1*",
			obj{"productos": []any{con(p, obj{"version": 6, "codigo": "PAP", "activo": true, "stockMinimo": "0.5", "unidades": us[:1]})}}},
		{natsapi.TipoCatalogoSnapshot, verProductos, "PAP/6/true/false/0.5/PQT:PK:1*", obj{"productos": []any{}}},
		{natsapi.TipoEstablecimiento, verEstablecimientos, "A01/0001/Almacén Norte/020101/true/true/3", est},
		{natsapi.TipoEstablecimiento, verEstablecimientos, "A01/0001/Almacén Norte/020101/true/true/3", con(est, obj{"version": 2, "nombre": "Viejo"})},
		{natsapi.TipoEstablecimiento, verEstablecimientos, "A01/0001/Nuevo/020101/false/false/4", con(est, obj{"version": 4, "nombre": "Nuevo", "activo": false, "esAlmacen": false})},
	} {
		if err := e.aplicar(t, tid, c.tipo, c.d); err != nil {
			t.Fatalf("%s: %v", c.tipo, err)
		}
		comprobar(t, c.tipo, e.texto(t, tid, c.ver), c.espera)
	}
}

// H-INV-11: solo una versión mayor, y entonces reemplaza completas las asignaciones.
func TestReplicas_Usuarios(t *testing.T) {
	e := nuevoEntorno(t)
	tid := testkit.TenantA
	u := con(data(t, ejemplo(t, "organizacion/ejemplos/UsuarioEmpresaActualizado")), obj{"todosEstablecimientos": false})
	e1, e2, e3 := "01938f00-0000-7000-8000-0000000a0001", "01938f00-0000-7000-8000-0000000a0002", "01938f00-0000-7000-8000-0000000a0003"
	snapshot := func(us ...any) obj {
		return obj{"establecimientos": []any{}, "usuarios": append([]any{}, us...), "modulos": obj{"inventario": true, "facturacionElectronica": true, "version": 1}}
	}
	for i, c := range []struct {
		tipo   string
		d      obj
		espera string // todos/activo/versión/establecimientos
	}{
		{natsapi.TipoUsuarioActualizado, con(u, obj{"version": 2, "estado": "ACTIVO", "establecimientoIds": []string{e1, e2}}), "false/true/2/0000000a0001,0000000a0002"},
		{natsapi.TipoUsuarioRegistrado, con(u, obj{"version": 1, "estado": "INVITADO", "establecimientoIds": []string{e3}}), "false/true/2/0000000a0001,0000000a0002"},
		{natsapi.TipoUsuarioActualizado, con(u, obj{"version": 2, "estado": "ACTIVO", "establecimientoIds": []string{e3}}), "false/true/2/0000000a0001,0000000a0002"},
		{natsapi.TipoUsuarioActualizado, con(u, obj{"version": 3, "estado": "ACTIVO", "establecimientoIds": []string{e2, e3}}), "false/true/3/0000000a0002,0000000a0003"},
		{natsapi.TipoUsuarioActualizado, con(u, obj{"version": 4, "estado": "ACTIVO", "establecimientoIds": []string{}}), "false/true/4"},
		{natsapi.TipoUsuarioActualizado, con(u, obj{"version": 5, "estado": "ACTIVO", "todosEstablecimientos": true, "establecimientoIds": []string{}}), "true/true/5"},
		{natsapi.TipoUsuarioDesactivado, con(u, obj{"version": 6, "estado": "INACTIVO", "todosEstablecimientos": false, "establecimientoIds": []string{e1}}), "false/false/6/0000000a0001"},
		{natsapi.TipoOrganizacionSnapshot, snapshot(con(u, obj{"version": 5, "estado": "ACTIVO", "establecimientoIds": []string{e3}})), "false/false/6/0000000a0001"},
		{natsapi.TipoOrganizacionSnapshot, snapshot(), "false/false/6/0000000a0001"},
		{natsapi.TipoOrganizacionSnapshot, snapshot(con(u, obj{"version": 7, "estado": "INVITADO", "establecimientoIds": []string{e3}})), "false/true/7/0000000a0003"},
	} {
		if err := e.aplicar(t, tid, c.tipo, c.d); err != nil {
			t.Fatalf("paso %d: %v", i, err)
		}
		comprobar(t, fmt.Sprint("paso ", i), e.texto(t, tid, verUsuarios), c.espera)
	}
	comprobar(t, "otra empresa", e.texto(t, testkit.TenantB, verUsuarios), "")
}

// estado_tenant (H-INV-09): apagado, reactivación y snapshots.
func TestReplicas_EstadoTenant(t *testing.T) {
	e := nuevoEntorno(t)
	tid := testkit.TenantA
	evento := func(on bool, version int, ajuste bool) func() error {
		return func() error {
			return e.aplicar(t, tid, natsapi.TipoModulos, obj{"modulos": obj{"inventario": on, "facturacionElectronica": true, "version": version}, "requiereAjusteInicial": ajuste})
		}
	}
	snapshot := func(on bool, version int) func() error {
		return func() error {
			return e.aplicar(t, tid, natsapi.TipoOrganizacionSnapshot, obj{"establecimientos": []any{}, "usuarios": []any{}, "modulos": obj{"inventario": on, "facturacionElectronica": true, "version": version}})
		}
	}
	activar := func() error { // lo que hará el cierre del conteo (T7)
		_, err := e.exec(t.Context(), tid, "UPDATE estado_tenant SET estado = 'ACTIVO', version = version + 1")
		return err
	}
	for i, p := range []struct {
		paso   string
		hacer  func() error
		espera string // estado/módulo/version/modulo_version
	}{
		{"empresa nueva", evento(true, 1, true), "INICIALIZANDO/true/1/1"},
		{"conteo cerrado", activar, "ACTIVO/true/2/1"},
		{"otro módulo cambió", evento(true, 2, false), "ACTIVO/true/2/2"},
		{"snapshot con el módulo encendido", snapshot(true, 4), "ACTIVO/true/2/2"},
		{"apagado, publicado antes que ese snapshot", evento(false, 3, false), "APAGADO/false/3/3"},
		{"reactivación, ídem", evento(true, 4, true), "INICIALIZANDO/true/4/4"},
		{"apagado repetido, viejo", evento(false, 3, false), "INICIALIZANDO/true/4/4"},
		{"conteo cerrado otra vez", activar, "ACTIVO/true/5/4"},
		{"reactivación sin haber visto el apagado", evento(true, 6, true), "INICIALIZANDO/true/6/6"},
		{"snapshot con el módulo apagado", snapshot(false, 7), "APAGADO/false/7/7"},
		{"snapshot con el módulo encendido de nuevo", snapshot(true, 8), "INICIALIZANDO/true/8/8"},
	} {
		if err := p.hacer(); err != nil {
			t.Fatalf("%d %s: %v", i, p.paso, err)
		}
		comprobar(t, p.paso, e.texto(t, tid, verEstado), p.espera)
	}
	comprobar(t, "otra empresa", e.texto(t, testkit.TenantB, verEstado), "")
}

// Facturación electrónica (H-INV-06) lleva su propia versión: un snapshot de la
// misma versión llena la de una empresa anterior a la columna.
func TestReplicas_Facturacion(t *testing.T) {
	e := nuevoEntorno(t)
	tid := testkit.TenantA
	if _, err := e.exec(t.Context(), tid, `INSERT INTO estado_tenant (tenant_id, modulo_on, estado, modulo_version) VALUES ('{T}', true, 'ACTIVO', 5)`); err != nil {
		t.Fatal(err)
	}
	const ver = `SELECT concat_ws('/', facturacion_on::text, facturacion_version, estado, modulo_version) FROM estado_tenant`
	comprobar(t, "desconocida", e.texto(t, tid, ver), "0/ACTIVO/5")
	for i, p := range []struct {
		snapshot, on bool
		version      int
		espera       string
	}{
		{true, false, 5, "false/5/ACTIVO/5"},
		{false, true, 4, "false/5/ACTIVO/5"},
		{true, true, 7, "true/7/ACTIVO/5"},
		{false, false, 6, "true/7/ACTIVO/6"},
		{false, false, 8, "false/8/ACTIVO/8"},
	} {
		d, tipo := obj{"modulos": obj{"inventario": true, "facturacionElectronica": p.on, "version": p.version}, "requiereAjusteInicial": false}, natsapi.TipoModulos
		if p.snapshot {
			d["establecimientos"], d["usuarios"], tipo = []any{}, []any{}, natsapi.TipoOrganizacionSnapshot
		}
		if err := e.aplicar(t, tid, tipo, d); err != nil {
			t.Fatal(err)
		}
		comprobar(t, fmt.Sprint("paso ", i), e.texto(t, tid, ver), p.espera)
	}
}

// Un dato que no cumple el contrato es un error y no deja nada guardado.
func TestReplicas_Invalidos(t *testing.T) {
	e := nuevoEntorno(t)
	p := data(t, ejemplo(t, "catalogo/ejemplos/ProductoRegistrado"))
	u := p["unidades"].([]any)[0].(obj)
	est := data(t, ejemplo(t, "organizacion/ejemplos/EstablecimientoActualizado"))
	usu := data(t, ejemplo(t, "organizacion/ejemplos/UsuarioEmpresaRegistrado"))
	mods := obj{"inventario": true, "facturacionElectronica": true, "version": 1}
	casos := map[string]struct {
		tipo string
		d    any
	}{
		"snapshot sin productos":       {natsapi.TipoCatalogoSnapshot, obj{}},
		"snapshot con uno malo":        {natsapi.TipoCatalogoSnapshot, obj{"productos": []any{con(p, obj{"id": uuid.NewString()}), sin(p, "activo")}}},
		"snapshot sin módulos":         {natsapi.TipoOrganizacionSnapshot, obj{"establecimientos": []any{est}, "usuarios": []any{usu}}},
		"snapshot sin usuarios":        {natsapi.TipoOrganizacionSnapshot, obj{"establecimientos": []any{est}, "modulos": mods}},
		"snapshot sin establecimiento": {natsapi.TipoOrganizacionSnapshot, obj{"usuarios": []any{usu}, "modulos": obj{"inventario": true, "facturacionElectronica": true, "version": 1}}},
		"módulos sin inventario":       {natsapi.TipoModulos, obj{"modulos": obj{"facturacionElectronica": true, "version": 1}, "requiereAjusteInicial": false}},
		"módulos sin facturación":      {natsapi.TipoModulos, obj{"modulos": obj{"inventario": true, "version": 1}, "requiereAjusteInicial": false}},
		"módulos sin ajuste":           {natsapi.TipoModulos, obj{"modulos": obj{"inventario": true, "facturacionElectronica": true, "version": 1}}},
		"tipo ajeno":                   {"pe.sisventas.catalogo.ReferenciaCatalogoActualizada.v1", obj{}},
	}
	for _, k := range []string{"id", "codigo", "nombre", "controlaLotes", "categoriaId", "activo", "version", "unidades"} {
		casos["producto sin "+k] = struct {
			tipo string
			d    any
		}{natsapi.TipoProductoRegistrado, sin(p, k)}
	}
	for k, v := range (obj{"factor": "0", "nombre": "", "esBase": false, "id": nil, "activo": nil}) {
		casos[fmt.Sprintf("unidad con %s=%v", k, v)] = struct {
			tipo string
			d    any
		}{natsapi.TipoProductoRegistrado, con(p, obj{"unidades": []any{con(u, obj{k: v})}})}
	}
	for _, v := range []string{"-1", "1e3", "NaN", "1.0000001", ""} {
		casos["stockMinimo "+v] = struct {
			tipo string
			d    any
		}{natsapi.TipoProductoRegistrado, con(p, obj{"stockMinimo": v})}
	}
	for _, k := range []string{"codigo", "codigoSunat", "nombre", "direccion", "ubigeo", "esAlmacen", "activo", "version"} {
		casos["establecimiento sin "+k] = struct {
			tipo string
			d    any
		}{natsapi.TipoEstablecimiento, sin(est, k)}
	}
	for k, v := range (obj{"usuarioId": nil, "todosEstablecimientos": nil, "establecimientoIds": nil, "estado": "OTRO", "version": 0}) {
		malo := con(usu, obj{k: v})
		casos[fmt.Sprintf("usuario con %s=%v", k, v)] = struct {
			tipo string
			d    any
		}{natsapi.TipoUsuarioActualizado, malo}
		casos["snapshot con usuario sin "+k] = struct {
			tipo string
			d    any
		}{natsapi.TipoOrganizacionSnapshot, obj{"establecimientos": []any{est}, "modulos": mods, "usuarios": []any{usu, sin(malo, k)}}}
	}
	for nombre, c := range casos {
		t.Run(nombre, func(t *testing.T) {
			if err := e.aplicar(t, testkit.TenantA, c.tipo, c.d); err == nil {
				t.Error("se esperaba error")
			}
		})
	}
	for _, v := range []string{verProductos, verEstablecimientos, verEstado, verUsuarios} {
		comprobar(t, "nada guardado", e.texto(t, testkit.TenantA, v), "")
	}
}
