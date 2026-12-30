package httpapi_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sygns13/sisventas-v2-libs-go/auth"
	authkit "github.com/sygns13/sisventas-v2-libs-go/auth/testkit"
	"github.com/sygns13/sisventas-v2-libs-go/httpx"

	httpapi "github.com/sygns13/sisventas-v2-inventario/internal/adaptadores/http"
	"github.com/sygns13/sisventas-v2-inventario/internal/permisos"
)

// El prefijo exige un usuario con empresa; con él, sin comandos todavía, 404.
func TestRutas(t *testing.T) {
	idp := authkit.NuevoIdP(t)
	cfg := idp.Config()
	cfg.Politica = permisos.Politica()
	v, err := auth.NewVerifier(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	h := httpx.Handler(httpx.Config{}, httpapi.Rutas(httpapi.Opciones{Autenticacion: auth.HTTPMiddleware(v)}))
	valido := idp.Usuario(authkit.TenantA, "almacenero")

	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, httpapi.Prefijo+"/movimientos", nil)
	req.Header.Set("Authorization", "Bearer "+idp.Firmar(valido))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound || rec.Header().Get("Content-Type") != "application/problem+json" {
		t.Fatalf("con token = %d %s", rec.Code, rec.Header().Get("Content-Type"))
	}
	authkit.Suite{IdP: idp, Valido: valido, Llamar: authkit.LlamadaHTTP(h, http.MethodPost, httpapi.Prefijo+"/movimientos")}.Ejecutar(t)
}
