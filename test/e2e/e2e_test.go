//go:build e2e

// Prueba de punta a punta contra el stack local (task e2e, 07-inventario T2):
// borde (Traefik con ForwardAuth → JWT validado otra vez en el servicio, con sus permisos) y
// carga de las réplicas con `inventario replicas`: cuenta svc-inventario →
// gRPC de Organización y Catálogo → snapshots por NATS → r_*, iguales al
// origen.
//
// Requiere `task up:inventario` en ../plataforma, la semilla de usuarios
// sintéticos (en ../identidad: `task k6 -- semilla.js`) y una empresa en
// Organización (orgctl o ../migracion-datos).
package e2e_test

import (
	"context"
	"net"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sygns13/sisventas-v2-libs-go/auth/testkit/kc"
)

func env(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

// cliente HTTPS que resuelve *.<dominio> a 127.0.0.1 (Windows no resuelve
// *.localhost fuera del navegador). El certificado de mkcert es de confianza.
func cliente() *http.Client {
	d := &net.Dialer{Timeout: 5 * time.Second}
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
		return d.DialContext(ctx, network, net.JoinHostPort("127.0.0.1", env("SV_HTTPS_PORT", "443")))
	}
	return &http.Client{Transport: tr, Timeout: 15 * time.Second}
}

func TestE2E_Borde(t *testing.T) {
	dominio := env("SV_DOMINIO", "sisventas.localhost")
	c := cliente()
	pedir := func(token, ruta string) (int, string) {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "https://app."+dominio+"/api/inventario/"+ruta, strings.NewReader("{}"))
		if err != nil {
			t.Fatal(err)
		}
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
			req.Header.Set("Idempotency-Key", uuid.NewString())
		}
		res, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = res.Body.Close()
		return res.StatusCode, res.Header.Get("Content-Type")
	}
	if e, ct := pedir("", "movimientos"); e != http.StatusUnauthorized || ct != "application/problem+json" {
		t.Errorf("sin token = %d %s", e, ct)
	}
	idp := kc.Nuevo(t, "https://auth."+dominio+"/realms/sisventas", c)
	vendedor, almacenero := idp.Token(t, kc.VendA), idp.Token(t, kc.AlmacenB)
	for _, p := range []struct {
		nombre, token, ruta string
		estado              int
	}{
		{"ruta inexistente", vendedor, "no-existe", http.StatusNotFound},
		{"vendedor sin inventario:movimientos", vendedor, "movimientos", http.StatusForbidden},
		{"almacenero con el cuerpo vacío", almacenero, "movimientos", http.StatusUnprocessableEntity},
		{"transferencia de un vendedor", vendedor, "transferencias", http.StatusForbidden},
		{"transferencia vacía", almacenero, "transferencias", http.StatusUnprocessableEntity},
		{"cierre del conteo de un vendedor", vendedor, "conteo-inicial/" + uuid.NewString() + "/cerrar", http.StatusForbidden},
		{"cierre sin conteo inicial en curso", almacenero, "conteo-inicial/" + uuid.NewString() + "/cerrar", http.StatusConflict},
	} {
		if e, ct := pedir(p.token, p.ruta); e != p.estado || ct != "application/problem+json" {
			t.Errorf("%s = %d %s, se esperaba %d del servicio", p.nombre, e, ct, p.estado)
		}
	}
}

func ejecutar(t *testing.T, args ...string) (string, error) {
	t.Helper()
	// Sin el contexto de la prueba: la limpieza corre cuando ya está cancelado.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(t.Context()), time.Minute)
	defer cancel()
	b, err := exec.CommandContext(ctx, "docker", append([]string{"exec"}, args...)...).CombinedOutput()
	return strings.TrimSpace(string(b)), err
}

func consultar(t *testing.T, bd, sql string) string {
	t.Helper()
	s, err := ejecutar(t, "sisventas-v2-postgres-1", "psql", "-U", "postgres", "-d", bd, "-v", "ON_ERROR_STOP=1", "-qAtc", sql)
	if err != nil {
		t.Fatalf("%s: %v\n%s", bd, err, s)
	}
	return s
}

func TestE2E_ReplicasDesdeSnapshots(t *testing.T) {
	tid := env("SV_E2E_TENANT", consultar(t, "organizacion", "SELECT id FROM empresas ORDER BY id DESC LIMIT 1"))
	if len(tid) != 36 {
		t.Fatalf("sin empresas en Organización (orgctl empresa crear): %q", tid)
	}
	deTenant := " WHERE tenant_id = '" + tid + "'"
	comparaciones := []struct{ nombre, bd, origen, replica string }{
		{"productos", "catalogo",
			"SELECT id, codigo, nombre, controla_lotes, stock_minimo, categoria_id, marca_id, activo, version FROM productos" + deTenant + " ORDER BY id",
			"SELECT id, codigo, nombre, controla_lotes, stock_minimo, categoria_id, marca_id, activo, version FROM r_productos" + deTenant + " ORDER BY id"},
		{"unidades", "catalogo",
			"SELECT u.id, u.producto_id, m.nombre, m.abreviatura, m.codigo_sunat, u.factor, u.es_base, u.activo FROM producto_unidades u JOIN unidades_medida m ON m.id = u.unidad_medida_id WHERE u.tenant_id = '" + tid + "' ORDER BY u.id",
			"SELECT id, producto_id, nombre, abreviatura, codigo_sunat, factor, es_base, activo FROM r_producto_unidades" + deTenant + " ORDER BY id"},
		{"establecimientos", "organizacion",
			"SELECT id, codigo, codigo_sunat, nombre, direccion, ubigeo, es_almacen, activo, version FROM establecimientos" + deTenant + " ORDER BY id",
			"SELECT id, codigo, codigo_sunat, nombre, direccion, ubigeo, es_almacen, activo, version FROM r_establecimientos" + deTenant + " ORDER BY id"},
		{"usuarios", "organizacion",
			"SELECT id, todos_establecimientos, estado IN ('INVITADO', 'ACTIVO'), version, ARRAY(SELECT e.establecimiento_id FROM usuario_establecimientos e WHERE e.tenant_id = u.tenant_id AND e.usuario_id = u.id ORDER BY 1) FROM usuarios_empresa u" + deTenant + " ORDER BY id",
			"SELECT usuario_id, todos_establecimientos, activo, version, ARRAY(SELECT e.establecimiento_id FROM r_usuario_establecimientos e WHERE e.tenant_id = u.tenant_id AND e.usuario_id = u.usuario_id ORDER BY 1) FROM r_usuarios u" + deTenant + " ORDER BY usuario_id"},
		{"módulo", "organizacion",
			"SELECT habilitado FROM modulos_empresa" + deTenant + " AND upper(modulo) = 'INVENTARIO'",
			"SELECT modulo_on FROM estado_tenant" + deTenant},
		{"facturación electrónica", "organizacion",
			"SELECT habilitado FROM modulos_empresa" + deTenant + " AND upper(modulo) = 'FACTURACION_ELECTRONICA'",
			"SELECT facturacion_on FROM estado_tenant" + deTenant},
	}

	// Réplicas vacías: lo que aparezca después viene de los snapshots. El estado
	// del tenant no se toca (desde T7 es dato propio).
	consultar(t, "inventario", "DELETE FROM r_producto_unidades"+deTenant+"; DELETE FROM r_productos"+deTenant+"; DELETE FROM r_establecimientos"+deTenant+
		"; DELETE FROM r_usuario_establecimientos"+deTenant+"; DELETE FROM r_usuarios"+deTenant)
	out, err := ejecutar(t, "sisventas-v2-inventario-1", "/inventario", "replicas", "-tenant", tid)
	if err != nil || !strings.Contains(out, "snapshots encolados: organizacion=1") {
		t.Fatalf("inventario replicas: %v\n%s", err, out)
	}
	t.Log(out)

	for _, c := range comparaciones {
		origen, replica := consultar(t, c.bd, c.origen), ""
		if origen == "" {
			t.Errorf("%s: el origen no tiene filas", c.nombre)
		}
		for lim := time.Now().Add(20 * time.Second); time.Now().Before(lim); time.Sleep(200 * time.Millisecond) {
			if replica = consultar(t, "inventario", c.replica); replica == origen {
				break
			}
		}
		if replica != origen {
			t.Errorf("%s distintos:\n--- origen\n%s\n--- réplica\n%s", c.nombre, origen, replica)
			continue
		}
		t.Logf("%s: %d filas iguales al origen", c.nombre, strings.Count(origen, "\n")+1)
	}

	// Sin empresa no pide nada (vacío significaría "todas").
	if out, err := ejecutar(t, "sisventas-v2-inventario-1", "/inventario", "replicas"); err == nil || !strings.Contains(out, "uso:") {
		t.Errorf("sin -tenant: %v\n%s", err, out)
	}
}
