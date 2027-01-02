//go:build e2e

package e2e_test

// Flujo del almacenero de punta a punta (07-inventario T10), con la empresa B
// de la semilla: el admin enciende el módulo y crea un producto con lotes y dos
// establecimientos, y cierra el conteo inicial; el almacenero, con uno solo
// asignado, ingresa un lote y lo transfiere con guía de remisión al otro, donde
// no puede retirar hasta que se lo asignan en Organización (H-INV-11). Lo
// comprueba con las consultas del subgrafo (kardex, movimientos de hoy,
// existencias, lotes).
//
// Facturación (11) no existe todavía: la prueba publica en NATS, con su
// usuario, los eventos de la guía, validados contra su contrato.
//
// Al terminar deja el stock en 0, da de baja lo que creó y devuelve los módulos
// de B a como estaban. El kardex y los documentos quedan: no se borran. Lee
// además SV_IMG_BUSYBOX, SV_NATS_PORT y SV_NATS_FACTURACION_PASSWORD.

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sygns13/sisventas-v2-libs-go/auth/testkit/kc"
	"github.com/sygns13/sisventas-v2-libs-go/eventos"

	"github.com/sygns13/sisventas-v2-inventario/internal/contratos"
)

type obj = map[string]any

// requerida es una variable que pone task e2e (plataforma/.env, versions.env).
func requerida(t *testing.T, k string) string {
	t.Helper()
	v := env(k, "")
	if v == "" {
		t.Fatalf("falta la variable %s: correr con task e2e", k)
	}
	return v
}

// usuario llama a la API por Traefik con su token.
type usuario struct {
	base string // https://app.<dominio>/api
	c    *http.Client
	tok  string
}

// pedir envía cuerpo (nil = vacío), exige el estado y decodifica la respuesta
// en v si no es nil. version > 0 va en If-Match. No usa el contexto de la
// prueba: la limpieza corre cuando ya está cancelado.
func (u usuario) pedir(t *testing.T, metodo, ruta string, version int, cuerpo any, estado int, v any) {
	t.Helper()
	b := []byte{}
	if cuerpo != nil {
		var err error
		if b, err = json.Marshal(cuerpo); err != nil {
			t.Fatal(err)
		}
	}
	req, err := http.NewRequestWithContext(context.WithoutCancel(t.Context()), metodo, u.base+ruta, bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Idempotency-Key", uuid.NewString())
	req.Header.Set("Authorization", "Bearer "+u.tok)
	if version > 0 {
		req.Header.Set("If-Match", strconv.Quote(strconv.Itoa(version)))
	}
	res, err := u.c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	r, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	if res.StatusCode != estado {
		t.Fatalf("%s %s = %d %s, se esperaba %d", metodo, ruta, res.StatusCode, r, estado)
	}
	if v != nil {
		if err := json.Unmarshal(r, v); err != nil {
			t.Fatalf("%s %s: %v: %s", metodo, ruta, err, r)
		}
	}
}

// crear da de alta un recurso, devuelve su id y lo da de baja al terminar.
func (u usuario) crear(t *testing.T, ruta string, cuerpo, v any) string {
	t.Helper()
	var crudo json.RawMessage
	u.pedir(t, http.MethodPost, ruta, 0, cuerpo, http.StatusCreated, &crudo)
	var m struct{ ID string }
	if err := json.Unmarshal(crudo, &m); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { u.pedir(t, http.MethodPost, ruta+"/"+m.ID+"/desactivar", 0, nil, http.StatusNoContent, nil) })
	if v != nil {
		if err := json.Unmarshal(crudo, v); err != nil {
			t.Fatal(err)
		}
	}
	return m.ID
}

// graphql consulta el subgrafo por la red interna: Traefik no lo enruta (R252).
// El token y la consulta van por el entorno, no en argv.
func (u usuario) graphql(t *testing.T, consulta string, variables obj, v any) {
	t.Helper()
	cuerpo, err := json.Marshal(obj{"query": consulta, "variables": variables})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "docker", "run", "--rm", "--network", "sv-internal", "-e", "TOK", "-e", "Q",
		requerida(t, "SV_IMG_BUSYBOX"), "sh", "-c",
		`wget -q -O - -T 15 --header "Authorization: Bearer $TOK" --header "Content-Type: application/json" `+
			`--post-data "$Q" http://inventario:8080/graphql`)
	cmd.Env = append(os.Environ(), "TOK="+u.tok, "Q="+string(cuerpo))
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		t.Fatalf("graphql: %v: %s", err, errb.String())
	}
	var res struct {
		Data   json.RawMessage
		Errors []json.RawMessage
	}
	if err := json.Unmarshal(out.Bytes(), &res); err != nil || len(res.Errors) > 0 {
		t.Fatalf("graphql: %v: %s", err, out.String())
	}
	if err := json.Unmarshal(res.Data, v); err != nil {
		t.Fatalf("graphql: %v: %s", err, out.String())
	}
}

// esperar repite listo cada 200 ms hasta que da true; a los 20 s falla.
func esperar(t *testing.T, que string, listo func() bool) {
	t.Helper()
	for lim := time.Now().Add(20 * time.Second); !listo(); time.Sleep(200 * time.Millisecond) {
		if time.Now().After(lim) {
			t.Fatalf("no llegó a tiempo: %s", que)
		}
	}
}

func igual(t *testing.T, que, hay, quiero string) {
	t.Helper()
	if hay != quiero {
		t.Errorf("%s:\n  hay    %s\n  quiero %s", que, hay, quiero)
	}
}

// deB: condición de las filas de la empresa B.
var deB = " tenant_id = '" + kc.TenantB.String() + "'"

// encenderModulos enciende por la API INVENTARIO y FACTURACION_ELECTRONICA (la
// piden las guías) y espera la réplica. Al terminar deja los módulos como
// estaban. En un stack limpio B solo existe en el IdP: se crea como lo hace la
// e2e de organizacion.
func encenderModulos(t *testing.T, admin usuario) {
	t.Helper()
	consultar(t, "organizacion", `INSERT INTO empresas (id, ruc, razon_social, direccion_fiscal, ubigeo, estado)
	  VALUES ('`+kc.TenantB.String()+`', '20999999992', 'Empresa B (semilla e2e)', 'Av. Prueba 1', '150101', 'ACTIVA') ON CONFLICT (id) DO NOTHING`)
	campos := map[string]string{"INVENTARIO": "inventario", "CAJA": "caja", "COMPRAS": "compras", "PROMOCIONES": "promociones",
		"FACTURACION_ELECTRONICA": "facturacionElectronica"}
	antes := obj{}
	for _, c := range campos {
		antes[c] = false
	}
	for m := range strings.FieldsSeq(consultar(t, "organizacion", "SELECT modulo FROM modulos_empresa WHERE habilitado AND"+deB)) {
		antes[campos[m]] = true
	}
	guardar := func(modulos obj) {
		t.Helper()
		version, err := strconv.Atoi(consultar(t, "organizacion", "SELECT version_modulos FROM empresas WHERE id = '"+kc.TenantB.String()+"'"))
		if err != nil {
			t.Fatal(err)
		}
		admin.pedir(t, http.MethodPut, "/organizacion/modulos", version, modulos, http.StatusOK, nil)
	}
	if antes["inventario"] != true || antes["facturacionElectronica"] != true {
		t.Cleanup(func() { guardar(antes) })
		guardar(obj{"inventario": true, "facturacionElectronica": true,
			"caja": antes["caja"], "compras": antes["compras"], "promociones": antes["promociones"]})
	}
	esperar(t, "los módulos de B en la réplica (task replicas -- -tenant "+kc.TenantB.String()+")", func() bool {
		return consultar(t, "inventario", "SELECT modulo_on AND facturacion_on FROM estado_tenant WHERE"+deB) == "t"
	})
}

// sub del usuario, sin verificar el token: lo verifica el servicio.
func (u usuario) sub(t *testing.T) string {
	t.Helper()
	var c struct{ Sub string }
	partes := strings.Split(u.tok, ".")
	if len(partes) != 3 {
		t.Fatal("el token no es un JWT")
	}
	b, err := base64.RawURLEncoding.DecodeString(partes[1])
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, &c); err != nil || c.Sub == "" {
		t.Fatalf("token sin sub: %v", err)
	}
	return c.Sub
}

// darPerfiles: los usuarios de la semilla solo existen en el IdP; aquí, el
// admin con todos los establecimientos y el almacenero solo con uno. Entran por
// SQL, sin evento: la réplica se llena con un snapshot. La versión sale de
// la hora: siempre mayor que la que dejó otra corrida, y de 9 cifras como mucho
// (If-Match).
func darPerfiles(t *testing.T, admin, almacenero usuario, establecimiento string) {
	t.Helper()
	tid, a, b := kc.TenantB.String(), admin.sub(t), almacenero.sub(t)
	ids := " IN ('" + a + "', '" + b + "')"
	borrar := "DELETE FROM usuario_establecimientos WHERE" + deB + " AND usuario_id" + ids + "; DELETE FROM usuarios_empresa WHERE" + deB + " AND id" + ids + ";"
	t.Cleanup(func() {
		consultar(t, "organizacion", borrar)
		consultar(t, "inventario", "DELETE FROM r_usuario_establecimientos WHERE"+deB+" AND usuario_id"+ids+"; DELETE FROM r_usuarios WHERE"+deB+" AND usuario_id"+ids)
	})
	consultar(t, "organizacion", borrar+`
	  INSERT INTO usuarios_empresa (id, tenant_id, email, nombres, apellidos, roles, todos_establecimientos, estado, version) VALUES
	    ('`+a+`', '`+tid+`', '`+kc.AdminB+`', 'E2E', 'Admin', '{empresa-admin}', true, 'ACTIVO', (extract(epoch FROM now()) - 1700000000)::integer),
	    ('`+b+`', '`+tid+`', '`+kc.AlmacenB+`', 'E2E', 'Almacén', '{almacenero}', false, 'ACTIVO', (extract(epoch FROM now()) - 1700000000)::integer);
	  INSERT INTO usuario_establecimientos (tenant_id, usuario_id, establecimiento_id) VALUES ('`+tid+`', '`+b+`', '`+establecimiento+`')`)
	if out, err := ejecutar(t, "sisventas-v2-inventario-1", "/inventario", "replicas", "-tenant", tid); err != nil {
		t.Fatalf("inventario replicas: %v\n%s", err, out)
	}
	esperar(t, "los usuarios en la réplica", func() bool {
		return consultar(t, "inventario", "SELECT count(*) FROM r_usuarios WHERE activo AND"+deB+" AND usuario_id"+ids) == "2"
	})
}

// asignar le da al almacenero esos establecimientos por la API, como el admin
// en la pantalla de usuarios, y espera el evento.
func asignar(t *testing.T, admin, almacenero usuario, establecimientos ...string) {
	t.Helper()
	id := almacenero.sub(t)
	version, err := strconv.Atoi(consultar(t, "organizacion", "SELECT version FROM usuarios_empresa WHERE"+deB+" AND id = '"+id+"'"))
	if err != nil {
		t.Fatal(err)
	}
	admin.pedir(t, http.MethodPut, "/organizacion/usuarios/"+id, version, obj{
		"nombres": "E2E", "apellidos": "Almacén", "tipoDocumento": nil, "numeroDocumento": nil, "telefono": nil,
		"roles": []string{"almacenero"}, "establecimientos": obj{"todos": false, "ids": establecimientos},
	}, http.StatusOK, nil)
	esperar(t, "los establecimientos del almacenero en la réplica", func() bool {
		return consultar(t, "inventario", "SELECT version FROM r_usuarios WHERE"+deB+" AND usuario_id = '"+id+"'") == strconv.Itoa(version+1)
	})
}

// activarInventario cierra el conteo inicial de todos los establecimientos
// activos de B, también los que dejaron otras pruebas: lo hace el admin, que
// los tiene todos.
func activarInventario(t *testing.T, admin usuario) {
	t.Helper()
	estado := func() string { return consultar(t, "inventario", "SELECT estado FROM estado_tenant WHERE"+deB) }
	if estado() == "INICIALIZANDO" {
		var r struct {
			Estado     string
			Pendientes []string
		}
		for est := range strings.FieldsSeq(consultar(t, "inventario", "SELECT id FROM r_establecimientos WHERE activo AND"+deB)) {
			admin.pedir(t, http.MethodPost, "/inventario/conteo-inicial/"+est+"/cerrar", 0, obj{"aceptarAvisos": true}, http.StatusOK, &r)
		}
		if r.Estado != "ACTIVO" || len(r.Pendientes) > 0 {
			t.Fatalf("tras cerrar todos los conteos: %+v", r)
		}
	}
	if e := estado(); e != "ACTIVO" {
		t.Fatalf("inventario de B = %s", e)
	}
}

// publicarGuia hace de Facturación: toma el ejemplo del contrato, lo ajusta a
// la transferencia y lo publica en NATS con el usuario facturacion.
func publicarGuia(t *testing.T, js jetstream.JetStream, val *contratos.Validador, nombre string, guia, transferencia uuid.UUID) {
	t.Helper()
	b, err := os.ReadFile("../../contratos/eventos/facturacion/ejemplos/" + nombre + ".v1.json")
	if err != nil {
		t.Fatal(err)
	}
	var (
		ev   eventos.Event
		data obj
	)
	if err := json.Unmarshal(b, &ev); err != nil {
		t.Fatal(err)
	}
	if err := ev.Decode(&data); err != nil {
		t.Fatal(err)
	}
	data["guiaId"], data["origenId"] = guia, transferencia
	if ev.Data, err = json.Marshal(data); err != nil {
		t.Fatal(err)
	}
	ev.ID, ev.CorrelationID = uuid.Must(uuid.NewV7()), uuid.Must(uuid.NewV7())
	ev.TenantID, ev.Subject, ev.Time = kc.TenantB, guia, time.Now().UTC()
	sobre, err := json.Marshal(ev)
	if err != nil {
		t.Fatal(err)
	}
	if err := val.Validar(ev.Type, sobre); err != nil {
		t.Fatalf("%s no cumple su contrato: %v", ev.Type, err)
	}
	subject, err := eventos.SubjectNATS(ev.Type)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := js.Publish(t.Context(), subject, sobre, jetstream.WithMsgID(ev.ID.String())); err != nil {
		t.Fatalf("publicar %s: %v", subject, err)
	}
}

// Respuestas del subgrafo.
type (
	ref        struct{ ID string }
	movimiento struct {
		Tipo, CantidadBase, SaldoBase, CostoUnitario string
		Lote                                         *struct{ Codigo, FechaVencimiento string }
		Documento                                    ref
	}
	documento struct {
		ID, Tipo               string
		MotivoCodigo           *string
		EstablecimientoDestino *ref
		Movimientos            []movimiento
	}
	establecimiento struct {
		Kardex struct {
			Total int
			Items []movimiento
		}
		Hoy   struct{ Items []documento }
		Stock struct{ Items []existencia }
		Lotes struct{ Items []lote }
		Trasl struct{ Items []transferencia }
	}
	existencia struct {
		Producto                                          ref
		FisicoBase, DisponibleBase, CostoPromedio, Estado string
	}
	lote          struct{ Codigo, FechaVencimiento, FisicoBase, Situacion string }
	transferencia struct {
		ID              string
		Origen, Destino ref
		Guia            *struct {
			GuiaID, Serie, Numero *string
			Estado                string
		}
	}
)

const consultaEstablecimiento = `query($e: ID!, $p: ID!, $q: String!) {
  kardex: movimientos(establecimientoId: $e, productoId: $p) {
    total items { tipo cantidadBase saldoBase costoUnitario lote { codigo fechaVencimiento } documento { id } }
  }
  hoy: movimientosHoy(establecimientoId: $e) {
    items { id tipo motivoCodigo establecimientoDestino { id } movimientos { tipo cantidadBase } }
  }
  stock: inventario(establecimientoId: $e, buscar: $q) { items { producto { id } fisicoBase disponibleBase costoPromedio estado } }
  lotes(establecimientoId: $e, productoId: $p) { items { codigo fechaVencimiento fisicoBase situacion } }
  trasl: transferencias(establecimientoId: $e) { items { id origen { id } destino { id } guia { guiaId serie numero estado } } }
}`

func texto(s *string) string {
	if s == nil {
		return "-"
	}
	return *s
}

// kardex: "tipo cantidad→saldo@costo lote", del más reciente al más antiguo.
func (e establecimiento) kardex() string {
	out := make([]string, 0, len(e.Kardex.Items))
	for _, m := range e.Kardex.Items {
		l := "sin lote"
		if m.Lote != nil {
			l = m.Lote.Codigo + " " + m.Lote.FechaVencimiento
		}
		out = append(out, fmt.Sprintf("%s %s→%s@%s %s", m.Tipo, m.CantidadBase, m.SaldoBase, m.CostoUnitario, l))
	}
	return strings.Join(out, " | ")
}

// hoy: los documentos del panel "Movimientos de hoy".
func (e establecimiento) hoy() string {
	out := make([]string, 0, len(e.Hoy.Items))
	for _, d := range e.Hoy.Items {
		out = append(out, fmt.Sprintf("%s %s %s", d.ID, d.Tipo, texto(d.MotivoCodigo)))
	}
	return strings.Join(out, " | ")
}

func (e establecimiento) stock() string {
	out := make([]string, 0, len(e.Stock.Items)+len(e.Lotes.Items))
	for _, x := range e.Stock.Items {
		out = append(out, fmt.Sprintf("%s %s/%s@%s %s", x.Producto.ID, x.FisicoBase, x.DisponibleBase, x.CostoPromedio, x.Estado))
	}
	for _, l := range e.Lotes.Items {
		out = append(out, fmt.Sprintf("%s %s %s %s", l.Codigo, l.FisicoBase, l.FechaVencimiento, l.Situacion))
	}
	return strings.Join(out, " | ")
}

func (e establecimiento) guias() string {
	out := make([]string, 0, len(e.Trasl.Items))
	for _, x := range e.Trasl.Items {
		g := "sin guía"
		if x.Guia != nil {
			g = fmt.Sprintf("%s %s-%s %s", x.Guia.Estado, texto(x.Guia.Serie), texto(x.Guia.Numero), texto(x.Guia.GuiaID))
		}
		out = append(out, fmt.Sprintf("%s %s→%s %s", x.ID, x.Origen.ID, x.Destino.ID, g))
	}
	return strings.Join(out, " | ")
}

func TestE2E_Flujo(t *testing.T) {
	dominio := env("SV_DOMINIO", "sisventas.localhost")
	c := cliente()
	idp := kc.Nuevo(t, "https://auth."+dominio+"/realms/sisventas", c)
	admin := usuario{base: "https://app." + dominio + "/api", c: c, tok: idp.Token(t, kc.AdminB)}
	almacenero := admin
	almacenero.tok = idp.Token(t, kc.AlmacenB)

	// 1. El admin: módulos, dos almacenes y un producto con lotes que entra por
	// caja de 12. Son almacenes porque el último punto de venta no se da de baja.
	encenderModulos(t, admin)
	sufijo := strings.ToUpper(uuid.NewString()[:8])
	marca := "E2E-INV-" + sufijo
	establecer := func(n string) string {
		return admin.crear(t, "/organizacion/establecimientos", obj{
			"nombre": "Almacén " + n + " " + marca, "codigo": marca + n, "codigoSunat": fmt.Sprintf("%04d", 1000+rand.IntN(9000)),
			"esPuntoVenta": false, "esAlmacen": true, "direccion": "Jr. E2E " + n, "ubigeo": "150101",
		}, nil)
	}
	origen, destino := establecer("1"), establecer("2")
	cat := admin.crear(t, "/catalogo/categorias", obj{"nombre": marca}, nil)
	und := admin.crear(t, "/catalogo/unidades-medida", obj{"nombre": marca + " UND", "abreviatura": "U" + sufijo, "codigoSunat": "NIU"}, nil)
	caja := admin.crear(t, "/catalogo/unidades-medida", obj{"nombre": marca + " CJ", "abreviatura": "C" + sufijo, "codigoSunat": "BX"}, nil)
	var p struct {
		Unidades []struct {
			ID     string
			EsBase bool
		}
	}
	prod := admin.crear(t, "/catalogo/productos", obj{
		"codigo": marca, "nombre": "Yogur " + marca, "categoriaId": cat, "afectacionIgv": "10", "controlaLotes": true, "stockMinimo": "10",
		"unidades": []obj{{"unidadMedidaId": und, "factor": "1", "esBase": true}, {"unidadMedidaId": caja, "factor": "12", "esBase": false}},
	}, &p)
	var unidad, doce string
	for _, u := range p.Unidades {
		if u.EsBase {
			unidad = u.ID
		} else {
			doce = u.ID
		}
	}
	if unidad == "" || doce == "" {
		t.Fatalf("unidades del producto: %+v", p)
	}
	esperar(t, "el producto y los establecimientos en las réplicas", func() bool {
		return consultar(t, "inventario", "SELECT (SELECT count(*) FROM r_producto_unidades WHERE producto_id = '"+prod+
			"') + (SELECT count(*) FROM r_establecimientos WHERE id IN ('"+origen+"', '"+destino+"'))") == "4"
	})

	// 2. El almacenero, solo con el origen. El admin cierra el conteo inicial: el
	// inventario pasa a ACTIVO.
	darPerfiles(t, admin, almacenero, origen)
	activarInventario(t, admin)
	moverComo := func(t *testing.T, u usuario, tipo, est, motivo string, estado int, linea obj) (d struct{ ID string }) {
		t.Helper()
		linea["productoId"] = prod
		u.pedir(t, http.MethodPost, "/inventario/movimientos", 0, obj{
			"tipo": tipo, "establecimientoId": est, "motivoCodigo": motivo, "lineas": []obj{linea},
		}, estado, &d)
		return d
	}
	mover := func(tipo, est, motivo string, estado int, linea obj) struct{ ID string } {
		t.Helper()
		return moverComo(t, almacenero, tipo, est, motivo, estado, linea)
	}
	// Lo que quede al terminar, también si la prueba falla a medias, sale como merma.
	t.Cleanup(func() {
		for _, est := range []string{origen, destino} {
			queda := consultar(t, "inventario", "SELECT trim_scale(fisico) FROM existencias WHERE fisico > 0 AND producto_id = '"+prod+"' AND establecimiento_id = '"+est+"'")
			if queda != "" {
				moverComo(t, admin, "RETIRO", est, "MERMA", http.StatusCreated, obj{"productoUnidadId": unidad, "cantidad": queda})
			}
		}
		igual(t, "stock al terminar", consultar(t, "inventario", "SELECT COALESCE(sum(fisico), 0) = 0 FROM existencias WHERE producto_id = '"+prod+"'"), "t")
	})

	// 3. Ingresa 2 cajas a 24 soles en un lote nuevo; transfiere una con guía de
	// remisión al otro, que no tiene asignado, y retira 5 unidades de ahí cuando
	// se lo asignan, con el mismo token.
	vence := time.Now().AddDate(1, 0, 0).Format(time.DateOnly)
	ingreso := mover("INGRESO_LIBRE", origen, "BONIFICACION", http.StatusCreated, obj{
		"productoUnidadId": doce, "cantidad": "2", "costoUnitario": "24", "loteNuevo": obj{"codigo": "L-" + sufijo, "fechaVencimiento": vence},
	})
	var traslado struct{ ID uuid.UUID }
	almacenero.pedir(t, http.MethodPost, "/inventario/transferencias", 0, obj{
		"origenId": origen, "destinoId": destino, "motivo": "reposición e2e",
		"lineas": []obj{{"productoId": prod, "productoUnidadId": doce, "cantidad": "1"}},
		"guia": obj{"requerida": true, "datosTraslado": obj{
			"fechaInicio": time.Now().AddDate(0, 0, 2).Format(time.DateOnly), "modalidad": "02", "vehiculo": obj{"placa": "ABC123"},
			"conductor": obj{"tipoDocumento": "1", "numeroDocumento": "00000000", "nombres": "Conductor", "apellidos": "De Prueba",
				"licencia": "Q00000000"},
			"pesoBrutoTotal": "12.50", "unidadPeso": "KGM",
		}},
	}, http.StatusCreated, &traslado)
	enDestino := func() string {
		return consultar(t, "inventario", "SELECT trim_scale(fisico) || ' v' || version FROM existencias WHERE producto_id = '"+prod+"' AND establecimiento_id = '"+destino+"'")
	}
	antes := enDestino()
	mover("RETIRO", destino, "MERMA", http.StatusForbidden, obj{"productoUnidadId": unidad, "cantidad": "5"})
	igual(t, "stock del destino tras el 403", enDestino(), antes)
	asignar(t, admin, almacenero, origen, destino)
	retiro := mover("RETIRO", destino, "MERMA", http.StatusCreated, obj{"productoUnidadId": unidad, "cantidad": "5"})
	mover("RETIRO", destino, "MERMA", http.StatusUnprocessableEntity, obj{"productoUnidadId": unidad, "cantidad": "8"}) // quedan 7

	// 4. El kardex, los movimientos de hoy y el stock lo reflejan en los dos.
	ver := func(est string) (e establecimiento) {
		t.Helper()
		almacenero.graphql(t, consultaEstablecimiento, obj{"e": est, "p": prod, "q": marca}, &e)
		return e
	}
	enLote := " L-" + sufijo + " " + vence
	o, d := ver(origen), ver(destino)
	igual(t, "kardex del origen", o.kardex(), "TRANSFERENCIA_SALIDA -12→12@2"+enLote+" | INGRESO_LIBRE 24→24@2"+enLote)
	igual(t, "kardex del destino", d.kardex(), "RETIRO -5→7@2"+enLote+" | TRANSFERENCIA_INGRESO 12→12@2"+enLote)
	trasladoID := traslado.ID.String()
	igual(t, "movimientos de hoy del origen", o.hoy(), trasladoID+" TRANSFERENCIA - | "+ingreso.ID+" INGRESO_LIBRE BONIFICACION")
	igual(t, "movimientos de hoy del destino", d.hoy(), retiro.ID+" RETIRO MERMA | "+trasladoID+" TRANSFERENCIA -")
	igual(t, "stock del origen", o.stock(), prod+" 12/12@2 OK | L-"+sufijo+" 12 "+vence+" VIGENTE")
	igual(t, "stock del destino", d.stock(), prod+" 7/7@2 BAJO | L-"+sufijo+" 7 "+vence+" VIGENTE")
	ruta := trasladoID + " " + origen + "→" + destino
	igual(t, "guía sin emitir", o.guias(), ruta+" PENDIENTE --- -")

	// 5. La transferencia salió a NATS pidiendo la guía; "Facturación" la emite y
	// SUNAT la acepta.
	esperar(t, "TransferenciaRegistrada en NATS", func() bool {
		return consultar(t, "inventario", "SELECT payload->'data'->>'requiereGuia' FROM outbox WHERE tipo LIKE '%.TransferenciaRegistrada.v1' AND payload->>'subject' = '"+
			trasladoID+"' AND publicado_en IS NOT NULL") == "true"
	})
	val, err := contratos.NuevoValidador("../../contratos/eventos")
	if err != nil {
		t.Fatal(err)
	}
	nc, err := nats.Connect("nats://127.0.0.1:"+env("SV_NATS_PORT", "54222"), nats.UserInfo("facturacion", requerida(t, "SV_NATS_FACTURACION_PASSWORD")))
	if err != nil {
		t.Fatalf("NATS (¿SV_PUBLICAR_PUERTOS=1?): %v", err)
	}
	defer nc.Close()
	js, err := jetstream.New(nc)
	if err != nil {
		t.Fatal(err)
	}
	guia := uuid.Must(uuid.NewV7())
	for _, paso := range []struct{ evento, estado string }{{"GuiaRemisionEmitida", "PENDIENTE"}, {"GuiaRemisionEstadoCambiado", "ACEPTADA"}} {
		publicarGuia(t, js, val, paso.evento, guia, traslado.ID)
		esperar(t, paso.evento+" en la transferencia", func() bool {
			return consultar(t, "inventario", "SELECT guia->>'guiaId' = '"+guia.String()+"' AND guia->>'estado' = '"+paso.estado+
				"' FROM documentos_movimiento WHERE id = '"+trasladoID+"'") == "t"
		})
		igual(t, paso.evento, ver(destino).guias(), ruta+" "+paso.estado+" T001-12 "+guia.String())
	}
}
