package contratos

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const (
	dirCopia     = "../../contratos/eventos"
	dirContratos = "../../../contratos/eventos"
)

var copias = map[string]Copia{"eventos": Eventos, "proto": Proto, "graphql": GraphQL}

// Las copias versionadas cumplen su manifiesto.
func TestCopiaVerificada(t *testing.T) {
	for dir, c := range copias {
		if err := c.Verificar(filepath.Join("../../contratos", dir)); err != nil {
			t.Error(err)
		}
	}
}

// Las copias son byte a byte las de contratos (si el repo hermano está; en
// la CI del servicio solo están libs-go y plataforma).
func TestCopiaIgualAContratos(t *testing.T) {
	if _, err := os.Stat(filepath.Join(dirContratos, "_comun")); err != nil {
		t.Skip("sin ../contratos: se omite la comparación con la fuente")
	}
	for dir, c := range copias {
		dirFuente, dirCopia := filepath.Join("../../../contratos", dir), filepath.Join("../../contratos", dir)
		fuente, err := c.Archivos(dirFuente)
		if err != nil {
			t.Fatal(err)
		}
		copia, err := c.Archivos(dirCopia)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Join(fuente, ",") != strings.Join(copia, ",") {
			t.Fatalf("archivos distintos de contratos/%s: ejecutar `%s`\nfuente %v\ncopia  %v", dir, c.Sync, fuente, copia)
		}
		for _, rel := range fuente {
			a, _ := os.ReadFile(filepath.Join(dirCopia, filepath.FromSlash(rel)))
			b, _ := os.ReadFile(filepath.Join(dirFuente, filepath.FromSlash(rel)))
			if !bytes.Equal(a, b) {
				t.Errorf("%s difiere de contratos/%s: ejecutar `%s`", rel, dir, c.Sync)
			}
		}
	}
}

func TestVerificarDetectaAlteracion(t *testing.T) {
	tmp := t.TempDir()
	if err := Eventos.Copiar(dirCopia, tmp); err != nil {
		t.Fatal(err)
	}
	if err := Eventos.Verificar(tmp); err != nil {
		t.Fatal(err)
	}
	ruta := filepath.Join(tmp, "catalogo", "ProductoActualizado.v1.schema.json")
	b, _ := os.ReadFile(ruta)
	if err := os.WriteFile(ruta, append(b, ' '), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := Eventos.Verificar(tmp); err == nil || !strings.Contains(err.Error(), "SHA-256") {
		t.Fatalf("se esperaba error de SHA-256, fue %v", err)
	}
	if err := os.Remove(ruta); err != nil {
		t.Fatal(err)
	}
	if err := Eventos.Verificar(tmp); err == nil || !strings.Contains(err.Error(), "falta") {
		t.Fatalf("se esperaba archivo faltante, fue %v", err)
	}
}
