// gRPC interno (07-inventario T8, design §4.2): bufconn → interceptor de
// libs-go/auth → aplicación → PostgreSQL (RLS); InventarioSnapshot y el espejo
// de StockActualizado para la suscripción.
package integracion_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/nats-io/nats.go"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"

	"github.com/sygns13/sisventas-v2-libs-go/auth"
	"github.com/sygns13/sisventas-v2-libs-go/eventos"
	"github.com/sygns13/sisventas-v2-libs-go/tenant"

	grpcapi "github.com/sygns13/sisventas-v2-inventario/internal/adaptadores/grpc"
	pb "github.com/sygns13/sisventas-v2-inventario/internal/adaptadores/grpc/pb/sv/inventario/v1"
	natsapi "github.com/sygns13/sisventas-v2-inventario/internal/adaptadores/nats"
	"github.com/sygns13/sisventas-v2-inventario/internal/adaptadores/pg"
	"github.com/sygns13/sisventas-v2-inventario/internal/aplicacion"
	"github.com/sygns13/sisventas-v2-inventario/internal/permisos"
)

// clienteGRPC levanta el servidor real sobre bufconn, con el mismo
// verificador y política que el servicio.
func clienteGRPC(t *testing.T, a *api) pb.InventarioServiceClient {
	t.Helper()
	cfg := a.idp.Config()
	cfg.Politica = permisos.Politica()
	v, err := auth.NewVerifier(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	lis := bufconn.Listen(1 << 20)
	srv := grpcapi.NuevoServidor(v, aplicacion.NuevasInternas(pg.NuevoRepositorio(a.app)))
	go func() { _ = srv.Serve(lis) }()
	t.Cleanup(srv.Stop)
	cc, err := grpc.NewClient("passthrough:///bufnet",
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) { return lis.DialContext(ctx) }),
		grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cc.Close() })
	return pb.NewInventarioServiceClient(cc)
}

func conToken(ctx context.Context, token string) context.Context {
	return metadata.AppendToOutgoingContext(ctx, "authorization", "Bearer "+token)
}

func (a *api) comoServicio(ctx context.Context, azp string) context.Context {
	return conToken(ctx, a.idp.Firmar(a.idp.Servicio(azp)))
}

// CAT-R7: lo que Catálogo consulta antes de cambiar la unidad base o el control
// de lotes de un producto.
func TestGRPC_ExistenciasYMovimientos(t *testing.T) {
	a := nuevaAPI(t)
	c := clienteGRPC(t, a)
	ctx := a.comoServicio(t.Context(), "svc-catalogo")
	resumen := func(tid uuid.UUID, producto string) string {
		t.Helper()
		r, err := c.ExistenciasYMovimientos(ctx, &pb.ExistenciasYMovimientosRequest{TenantId: tid.String(), ProductoId: producto})
		if err != nil {
			t.Fatal(err)
		}
		us := []string{}
		for _, u := range r.GetProductoUnidadIdsConMovimientos() {
			for _, n := range []string{"SIN/UND", "SIN/CJ"} {
				if ref(tid, n) == u {
					us = append(us, n)
				}
			}
		}
		slices.Sort(us)
		return fmt.Sprintf("%s %t %t %v %d", r.GetFisicoTotal(), r.GetTieneMovimientos(), r.GetTieneReservas(), us, len(r.GetProductoUnidadIdsConMovimientos()))
	}
	comprobar(t, "sin movimientos", resumen(tA, ref(tA, "SIN")), "0 false false [] 0")
	a.ingresar(t, linea(tA, "SIN/CJ", "2")).estado(201)
	a.ingresarEn(t, "EST2", linea(tA, "SIN/CJ", "0.5"))
	comprobar(t, "dos establecimientos", resumen(tA, ref(tA, "SIN")), "30 true false [SIN/CJ] 1")
	a.reservar(t, nuevaVenta(), lineaVenta("1", "SIN/UND", 3))
	comprobar(t, "con reserva", resumen(tA, ref(tA, "SIN")), "30 true true [SIN/CJ] 1")
	a.modulo(t, false, 2)
	comprobar(t, "apagado: congeladas, y la reserva hasta que expire", resumen(tA, ref(tA, "SIN")), "30 true true [SIN/CJ] 1")
	comprobar(t, "desconocido", resumen(tA, uuid.NewString()), "0 false false [] 0")
	comprobar(t, "RLS: el producto de otra empresa", resumen(tB, ref(tA, "SIN")), "0 false false [] 0")
}

func TestGRPC_ObtenerExistencias(t *testing.T) {
	a := nuevaAPI(t)
	c := clienteGRPC(t, a)
	a.ingresar(t, linea(tA, "SIN/UND", "5", "costoUnitario", "2.5"), linea(tA, "FRA/UND", "1")).estado(201)
	clave := func(p, e string) *pb.ClaveExistencia {
		return &pb.ClaveExistencia{ProductoId: ref(tA, p), EstablecimientoId: ref(tA, e)}
	}
	pedir := func(ctx context.Context, tid uuid.UUID, ks ...*pb.ClaveExistencia) (string, error) {
		r, err := c.ObtenerExistencias(ctx, &pb.ObtenerExistenciasRequest{TenantId: tid.String(), Claves: ks})
		out := []string{}
		for _, e := range r.GetExistencias() {
			out = append(out, fmt.Sprintf("%s/%s %s-%s=%s min %q %s @%q", nombreDe(e.GetProductoId()), nombreDe(e.GetEstablecimientoId()),
				e.GetFisico(), e.GetReservado(), e.GetDisponible(), e.GetMinimo(), e.GetEstado(), e.GetCostoPromedio()))
		}
		slices.Sort(out)
		return strings.Join(out, " | "), err
	}
	ctx := a.comoServicio(t.Context(), "svc-ventas")
	ks := []*pb.ClaveExistencia{clave("SIN", "EST"), clave("SIN", "EST"), clave("FRA", "EST"), clave("SIN", "EST2"), clave("LOT", "EST")}
	const want = `FRA/EST 1-0=1 min "" ESTADO_STOCK_OK @"" | SIN/EST 5-0=5 min "5" ESTADO_STOCK_BAJO @"2.5"`
	got, err := pedir(ctx, tA, ks...)
	if err != nil {
		t.Fatal(err)
	}
	comprobar(t, "existencias", got, want)
	if got, err = pedir(ctx, tB, ks...); err != nil || got != "" {
		t.Errorf("otra empresa: %q %v", got, err)
	}
	a.modulo(t, false, 2)
	got, err = pedir(ctx, tA, ks...)
	if err != nil {
		t.Fatal(err)
	}
	comprobar(t, "congeladas", got, want)
	for nombre, ks := range map[string][]*pb.ClaveExistencia{
		"ninguna": nil, "501": slices.Repeat([]*pb.ClaveExistencia{clave("SIN", "EST")}, 501), "id inválido": {{ProductoId: "x", EstablecimientoId: ref(tA, "EST")}},
	} {
		if _, err := pedir(ctx, tA, ks...); status.Code(err) != codes.InvalidArgument {
			t.Errorf("%s: %v", nombre, err)
		}
	}
}

// Solo cuentas de servicio, cada una con lo suyo; nunca un token de usuario.
func TestGRPC_Permisos(t *testing.T) {
	a := nuevaAPI(t)
	c := clienteGRPC(t, a)
	tid := tA.String()
	llamadas := []func(ctx context.Context) error{
		func(ctx context.Context) error {
			_, err := c.ExistenciasYMovimientos(ctx, &pb.ExistenciasYMovimientosRequest{TenantId: tid, ProductoId: ref(tA, "SIN")})
			return err
		},
		func(ctx context.Context) error {
			_, err := c.ObtenerExistencias(ctx, &pb.ObtenerExistenciasRequest{TenantId: tid, Claves: []*pb.ClaveExistencia{{ProductoId: ref(tA, "SIN"), EstablecimientoId: ref(tA, "EST")}}})
			return err
		},
		func(ctx context.Context) error {
			_, err := c.SolicitarSnapshots(ctx, &pb.SolicitarSnapshotsRequest{TenantIds: []string{tid}})
			return err
		},
		func(ctx context.Context) error {
			_, err := c.SolicitarSnapshots(ctx, &pb.SolicitarSnapshotsRequest{})
			return err
		},
	}
	const ok, no, sin = codes.OK, codes.PermissionDenied, codes.Unauthenticated
	for _, p := range []struct {
		nombre string
		ctx    context.Context
		want   [4]codes.Code
	}{
		{"sin token", t.Context(), [4]codes.Code{sin, sin, sin, sin}},
		{"empresa-owner", conToken(t.Context(), a.idp.Firmar(a.idp.Usuario(tA, "empresa-owner"))), [4]codes.Code{no, no, no, no}},
		{"platform-admin", conToken(t.Context(), a.idp.Firmar(a.idp.Plataforma())), [4]codes.Code{no, no, no, no}},
		{"svc-catalogo", a.comoServicio(t.Context(), "svc-catalogo"), [4]codes.Code{ok, no, no, no}},
		{"svc-ventas", a.comoServicio(t.Context(), "svc-ventas"), [4]codes.Code{no, ok, ok, no}},
		{"svc-compras", a.comoServicio(t.Context(), "svc-compras"), [4]codes.Code{no, ok, ok, no}},
		{"svc-reportes", a.comoServicio(t.Context(), "svc-reportes"), [4]codes.Code{no, no, ok, no}},
		{"svc-migracion", a.comoServicio(t.Context(), "svc-migracion"), [4]codes.Code{ok, ok, ok, ok}},
		{"svc-precios", a.comoServicio(t.Context(), "svc-precios"), [4]codes.Code{no, no, no, no}},
	} {
		for i, llamar := range llamadas {
			if got := status.Code(llamar(p.ctx)); got != p.want[i] {
				t.Errorf("%s, llamada %d: %s, se esperaba %s", p.nombre, i, got, p.want[i])
			}
		}
	}
}

// snapshots de la posición n en adelante del outbox.
func (a *api) snapshots(t *testing.T, n int) (out []obj) {
	t.Helper()
	for _, e := range a.eventos(t)[n:] {
		if e.tipo != aplicacion.TipoInventarioSnapshot || e.agregado != e.data["snapshotId"] || float64(e.version) != e.data["pagina"] {
			t.Fatalf("%s %s v%d", e.tipo, e.agregado, e.version)
		}
		if len(e.payload) > 950_000 {
			t.Errorf("página de %d bytes", len(e.payload))
		}
		out = append(out, e.data)
	}
	return out
}

func TestSnapshot_Pagina(t *testing.T) {
	a := nuevaAPI(t)
	c := clienteGRPC(t, a)
	ctx := a.comoServicio(t.Context(), "svc-reportes")
	a.ingresar(t, linea(tA, "SIN/CJ", "2", "costoUnitario", "12")).estado(201)
	a.lote(t, "L1", "9", "2099-12-31")
	a.transferir(t, "EST", "EST2", sinGuia(), linea(tA, "LOT/UND", "5")).estado(201)
	a.confirmar(t, nuevaVenta(), lineaVenta("1", "SIN/UND", 3))
	n := len(a.eventos(t))
	r, err := c.SolicitarSnapshots(ctx, &pb.SolicitarSnapshotsRequest{TenantIds: []string{tA.String(), tA.String()}})
	if err != nil || r.GetEventosEncolados() != 1 {
		t.Fatalf("%v %v", r, err)
	}
	s := a.snapshots(t, n)[0]
	comprobar(t, "cabecera", fmt.Sprintf("%v %v %v %v", s["pagina"], s["ultima"], s["estado"], s["estadoVersion"]), "1 true ACTIVO 1")
	res := []string{}
	for _, e := range s["existencias"].([]any) {
		e := e.(obj)
		res = append(res, fmt.Sprintf("%s/%s=%s", nombreDe(e["productoId"]), nombreDe(e["establecimientoId"]), e["fisico"]))
	}
	slices.Sort(res)
	comprobar(t, "existencias", strings.Join(res, " "), "LOT/EST2=5 LOT/EST=4 SIN/EST=21")
	if ls := s["lotes"].([]any); len(ls) != 2 {
		t.Errorf("%d lotes", len(ls))
	}
	docs := []string{}
	for _, d := range s["documentos"].([]any) {
		d := d.(obj)
		ms := []string{}
		for _, m := range d["movimientos"].([]any) {
			ms = append(ms, fmt.Sprint(m.(obj)["cantidadBase"]))
		}
		docs = append(docs, fmt.Sprint(d["tipo"], ms))
	}
	comprobar(t, "kardex en orden", strings.Join(docs, " "), "INGRESO_LIBRE[24] INGRESO_LIBRE[9] TRANSFERENCIA[-5 5] VENTA[-3]")
	comprobar(t, "cursor", fmt.Sprint(s["movimientosHasta"]), fmt.Sprint(s["documentos"].([]any)[3].(obj)["creadoEn"]))

	// Todas las empresas; una vacía también recibe su página, y una desconocida no encola nada.
	n = len(a.eventos(t))
	if r, err := c.SolicitarSnapshots(a.comoServicio(t.Context(), "svc-migracion"), &pb.SolicitarSnapshotsRequest{}); err != nil || r.GetEventosEncolados() != 2 {
		t.Fatalf("%v %v", r, err)
	}
	if evs := a.eventos(t)[n:]; len(evs) != 2 || evs[1].data["movimientosHasta"] != nil || evs[1].data["ultima"] != true {
		t.Errorf("%d páginas: %v", len(evs), evs)
	}
	n = len(a.eventos(t))
	if _, err := c.SolicitarSnapshots(ctx, &pb.SolicitarSnapshotsRequest{TenantIds: []string{tA.String(), uuid.NewString()}}); status.Code(err) != codes.NotFound || len(a.eventos(t)) != n {
		t.Errorf("empresa desconocida: %v", err)
	}
}

// Un kardex largo sale en varias páginas que caben en NATS, sin perder ni
// repetir movimientos, aunque un documento quede partido.
func TestSnapshot_VariasPaginas(t *testing.T) {
	a := nuevaAPI(t)
	const docs, porDoc = 5, 900
	for i := range docs {
		doc := uuid.Must(uuid.NewV7())
		a.sql(t, tA, `INSERT INTO documentos_movimiento (id, tenant_id, tipo, establecimiento_id, motivo_codigo, creado_en)
		              VALUES ($1, '{T}', 'AJUSTE', $2, 'CONTEO', now() + $3 * interval '1 ms')`, doc, ref(tA, "EST"), i)
		a.sql(t, tA, `INSERT INTO movimientos (id, tenant_id, documento_id, tipo, producto_id, establecimiento_id, cantidad_base, saldo_base, fecha_negocio, registrado_en)
		              SELECT gen_random_uuid(), '{T}', d.id, 'AJUSTE', $2, $3, 1, n + $5 * $4, (d.creado_en AT TIME ZONE 'America/Lima')::date, d.creado_en
		                FROM documentos_movimiento d, generate_series(1, $4::int) n WHERE d.id = $1`, doc, ref(tA, "SIN"), ref(tA, "EST"), porDoc, i)
	}
	n := len(a.eventos(t))
	enc, err := aplicacion.NuevasInternas(pg.NuevoRepositorio(a.app)).SolicitarSnapshots(t.Context(), []uuid.UUID{tA})
	if err != nil {
		t.Fatal(err)
	}
	pags := a.snapshots(t, n)
	if enc != len(pags) || enc < 2 {
		t.Fatalf("%d encoladas, %d páginas", enc, len(pags))
	}
	vistos, repetidos := map[string]bool{}, 0
	documentos := []string{}
	for i, p := range pags {
		if p["ultima"] != (i == len(pags)-1) || int(p["pagina"].(float64)) != i+1 || p["snapshotId"] != pags[0]["snapshotId"] {
			t.Errorf("página %d: %v %v", i, p["pagina"], p["ultima"])
		}
		for _, d := range p["documentos"].([]any) {
			d := d.(obj)
			documentos = append(documentos, d["id"].(string))
			for _, m := range d["movimientos"].([]any) {
				id := m.(obj)["id"].(string)
				if vistos[id] {
					repetidos++
				}
				vistos[id] = true
			}
		}
	}
	if len(vistos) != docs*porDoc || repetidos != 0 {
		t.Errorf("%d movimientos, %d repetidos", len(vistos), repetidos)
	}
	if u := slices.Compact(slices.Clone(documentos)); len(u) != docs || len(documentos) == docs {
		t.Errorf("documentos por página: %d, distintos y en orden: %d", len(documentos), len(u))
	}
}

// La instantánea ve un solo momento: lo que se registra mientras corre no
// aparece a medias (R355).
func TestSnapshot_UnSoloMomento(t *testing.T) {
	a := nuevaAPI(t)
	a.ingresar(t, linea(tA, "SIN/UND", "5")).estado(201)
	err := pg.NuevoRepositorio(a.app).EnInstantanea(tenant.With(t.Context(), tA), func(tx aplicacion.TxInstantanea) error {
		antes, err := tx.ExistenciasDesde(t.Context(), aplicacion.ClaveExistencia{}, 10)
		if err != nil {
			return err
		}
		a.ingresar(t, linea(tA, "SIN/UND", "1")).estado(201)
		ms, err := tx.MovimientosDesde(t.Context(), time.Time{}, uuid.Nil, 10)
		if len(antes) != 1 || antes[0].Fisico.String() != "5" || len(ms) != 1 {
			t.Errorf("%v %v", antes, ms)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

// INV-NF4: desde que se registra el movimiento hasta que el aviso llega al
// subject que escucha el router pasan menos de 2 s. Solo lleva las claves.
func TestINVNF4_AvisoDeStock(t *testing.T) {
	a := nuevaAPI(t)
	b := nuevoBus(t, a.entorno, "inventario")
	b.consumir(func(ctx context.Context) error {
		return eventos.RunRelay(ctx, a.relay, b.jsPub, eventos.RelayOpts{EspejoUI: natsapi.EspejoUI})
	})
	nc := b.jsCons.Conn()
	llegan := make(chan *nats.Msg, 10)
	sus, err := nc.ChanSubscribe("ui."+tA.String()+".inventario.stock.*", llegan)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = sus.Unsubscribe() }()
	if err := nc.Flush(); err != nil {
		t.Fatal(err)
	}
	inicio := time.Now()
	a.ingresar(t, linea(tA, "SIN/UND", "5")).estado(201)
	select {
	case m := <-llegan:
		demora := time.Since(inicio)
		comprobar(t, "subject", m.Subject, "ui."+tA.String()+".inventario.stock."+ref(tA, "EST"))
		var d obj
		if err := json.Unmarshal(m.Data, &d); err != nil {
			t.Fatal(err)
		}
		comprobar(t, "aviso", fmt.Sprint(d), fmt.Sprintf("map[__typename:StockEstablecimiento establecimientoId:%s]", ref(tA, "EST")))
		if demora > 2*time.Second {
			t.Errorf("el aviso tardó %s", demora)
		}
		t.Logf("el aviso tardó %s", demora)
	case <-time.After(10 * time.Second):
		t.Fatal("no llegó el aviso")
	}
}
