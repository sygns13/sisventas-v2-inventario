package httpapi_test

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sygns13/sisventas-v2-libs-go/auth"
	authkit "github.com/sygns13/sisventas-v2-libs-go/auth/testkit"
	"github.com/sygns13/sisventas-v2-libs-go/httpx"

	httpapi "github.com/sygns13/sisventas-v2-inventario/internal/adaptadores/http"
	"github.com/sygns13/sisventas-v2-inventario/internal/aplicacion"
	"github.com/sygns13/sisventas-v2-inventario/internal/dominio"
	"github.com/sygns13/sisventas-v2-inventario/internal/permisos"
)

// falso registra si una petición llegó a los casos de uso.
type falso struct{ llamadas int }

func (f *falso) RegistrarMovimiento(context.Context, string, aplicacion.DatosMovimiento) (dominio.Documento, error) {
	f.llamadas++
	return dominio.Documento{}, nil
}

func (f *falso) RegistrarAjuste(context.Context, string, aplicacion.DatosAjuste) (dominio.Documento, error) {
	f.llamadas++
	return dominio.Documento{}, nil
}

func (f *falso) RegistrarTransferencia(context.Context, string, aplicacion.DatosTransferencia) (dominio.Documento, error) {
	f.llamadas++
	return dominio.Documento{}, nil
}

func (f *falso) ModificarLote(context.Context, string, uuid.UUID, int, dominio.DatosLote) (dominio.Lote, error) {
	f.llamadas++
	return dominio.Lote{Version: 7}, nil
}

func (f *falso) OrdenarLotes(context.Context, string, uuid.UUID, uuid.UUID, []uuid.UUID) error {
	f.llamadas++
	return nil
}

func (f *falso) DesactivarLote(context.Context, string, uuid.UUID) error {
	f.llamadas++
	return nil
}

func (f *falso) CerrarConteoInicial(context.Context, string, uuid.UUID, bool) (aplicacion.EstadoConteo, error) {
	f.llamadas++
	return aplicacion.EstadoConteo{}, nil
}

func servidor(t *testing.T) (http.Handler, *authkit.IdP, *falso) {
	t.Helper()
	idp := authkit.NuevoIdP(t)
	cfg := idp.Config()
	cfg.Politica = permisos.Politica()
	v, err := auth.NewVerifier(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	f := &falso{}
	return httpx.Handler(httpx.Config{}, httpapi.Rutas(httpapi.Opciones{
		Autenticacion: auth.HTTPMiddleware(v),
		Idempotencia:  func(h http.Handler) http.Handler { return h },
		Inventario:    f,
		GraphQL:       http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }),
	})), idp, f
}

// El subgrafo está fuera de Prefijo, solo por POST y con la misma autenticación.
func TestRutas_GraphQL(t *testing.T) {
	h, idp, _ := servidor(t)
	for _, c := range []struct {
		metodo, token string
		want          int
	}{
		{http.MethodPost, idp.Firmar(idp.Usuario(uuid.New(), "vendedor")), http.StatusOK},
		{http.MethodPost, idp.Firmar(idp.Plataforma()), http.StatusForbidden},
		{http.MethodPost, "", http.StatusUnauthorized},
		{http.MethodGet, "", http.StatusMethodNotAllowed},
	} {
		req := httptest.NewRequestWithContext(t.Context(), c.metodo, httpapi.RutaGraphQL, nil)
		if c.token != "" {
			req.Header.Set("Authorization", "Bearer "+c.token)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != c.want {
			t.Errorf("%s: %d, se esperaba %d", c.metodo, rec.Code, c.want)
		}
	}
}

const (
	idLote = "/lotes/01938f00-0000-7000-8000-0000000e0001"
	cierre = "/conteo-inicial/01938f00-0000-7000-8000-0000000a0001/cerrar"
)

// Cada comando pasa el kit de seguridad: sin inventario:movimientos, 403.
func TestRutas_Seguridad(t *testing.T) {
	for _, c := range []struct{ metodo, ruta string }{
		{http.MethodPost, "/movimientos"}, {http.MethodPost, "/ajustes"}, {http.MethodPost, "/transferencias"}, {http.MethodPut, "/lotes/orden"},
		{http.MethodPut, idLote}, {http.MethodPost, idLote + "/desactivar"}, {http.MethodPost, cierre},
	} {
		t.Run(c.metodo+c.ruta, func(t *testing.T) {
			t.Parallel()
			h, idp, _ := servidor(t)
			authkit.Suite{
				IdP: idp, Llamar: authkit.LlamadaHTTP(h, c.metodo, httpapi.Prefijo+c.ruta),
				Valido: idp.Usuario(authkit.TenantA, "almacenero"), SinPermiso: idp.Usuario(authkit.TenantA, "vendedor"),
			}.Ejecutar(t)
		})
	}
}

func TestRutas_Formato(t *testing.T) {
	h, idp, f := servidor(t)
	token := idp.Firmar(idp.Usuario(authkit.TenantA, "empresa-admin"))
	const u = `"01938f00-0000-7000-8000-0000000d0001"`
	for _, c := range []struct {
		nombre, metodo, ruta, cuerpo, ifMatch string
		estado                                int
		campos                                string // con error, ordenados
	}{
		{"ruta inexistente", "POST", "/no-existe", "", "", 404, ""},
		{"cierre con un id que no es UUID", "POST", "/conteo-inicial/x/cerrar", "", "", 404, ""},
		{"cierre con el cuerpo roto", "POST", cierre, "{", "", 400, ""},
		{"cierre con otro campo", "POST", cierre, `{"forzar":true}`, "", 422, "forzar"},
		{"cierre con otro tipo", "POST", cierre, `{"aceptarAvisos":"si"}`, "", 422, "aceptarAvisos"},
		{"método", "GET", "/movimientos", "", "", 405, ""},
		{"cuerpo roto", "POST", "/movimientos", "{", "", 400, ""},
		{"dos objetos", "POST", "/ajustes", "{}{}", "", 400, ""},
		{"todo falta", "POST", "/movimientos", "{}", "", 422, "establecimientoId,lineas,motivoCodigo,tipo"},
		{"tenant en el cuerpo", "POST", "/movimientos", `{"tenantId":` + u + `}`, "", 422, "tenantId"},
		{"cantidad numérica", "POST", "/movimientos", `{"lineas":[{"cantidad":2}]}`, "", 422, "lineas.cantidad"},
		{"línea vacía", "POST", "/movimientos", `{"tipo":"RETIRO","motivoCodigo":"MERMA","establecimientoId":` + u + `,"lineas":[{"loteId":"x","loteNuevo":{}}]}`, "", 422,
			"lineas[0].cantidad,lineas[0].loteId,lineas[0].loteNuevo.codigo,lineas[0].productoId,lineas[0].productoUnidadId"},
		{"conteo vacío", "POST", "/ajustes", `{"motivoCodigo":"CONTEO","establecimientoId":` + u + `,"lineas":[{}]}`, "", 422, "lineas[0].cantidadContada,lineas[0].productoId"},
		{"transferencia vacía", "POST", "/transferencias", "{}", "", 422, "destinoId,guia,lineas,origenId"},
		{"transferencia con lote nuevo", "POST", "/transferencias", `{"lineas":[{"loteNuevo":{}}]}`, "", 422, "loteNuevo"},
		{"traslado con un campo de más", "POST", "/transferencias", `{"guia":{"datosTraslado":{"serie":"T001"}}}`, "", 422, "serie"},
		{"orden con id malo", "PUT", "/lotes/orden", `{"productoId":` + u + `,"establecimientoId":` + u + `,"loteIds":["x"]}`, "", 422, "loteIds[0]"},
		{"lote sin If-Match", "PUT", idLote, `{"codigo":"L"}`, "", 400, ""},
		{"If-Match débil", "PUT", idLote, `{"codigo":"L"}`, `W/"3"`, 400, ""},
		{"lote sin código", "PUT", idLote, `{}`, `"3"`, 422, "codigo"},
		{"id que no es UUID", "POST", "/lotes/1/desactivar", "", "", 404, ""},
	} {
		req := httptest.NewRequestWithContext(t.Context(), c.metodo, httpapi.Prefijo+c.ruta, strings.NewReader(c.cuerpo))
		req.Header.Set("Authorization", "Bearer "+token)
		if c.ifMatch != "" {
			req.Header.Set("If-Match", c.ifMatch)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		var p struct {
			Errors map[string][]string `json:"errors"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &p); err != nil || rec.Header().Get("Content-Type") != "application/problem+json" {
			t.Errorf("%s: no es un problem+json: %s", c.nombre, rec.Body)
		}
		if campos := strings.Join(slices.Sorted(maps.Keys(p.Errors)), ","); rec.Code != c.estado || campos != c.campos {
			t.Errorf("%s: %d %q, se esperaba %d %q", c.nombre, rec.Code, campos, c.estado, c.campos)
		}
	}
	if f.llamadas != 0 {
		t.Errorf("%d peticiones inválidas llegaron a los casos de uso", f.llamadas)
	}
}
