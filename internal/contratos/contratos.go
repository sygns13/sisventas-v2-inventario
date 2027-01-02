// Package contratos mantiene copias versionadas de lo que Inventario usa del
// repo contratos, con un manifiesto SHA-256 cada una (R180). Así las pruebas
// corren también en la CI del servicio, donde no está ese repo.
//
//   - Eventos: los de Catálogo, Organización, Ventas, Compras y Facturación que se consumen
//     (esquema y ejemplo; las pruebas pasan los ejemplos por los consumidores) y el
//     esquema de los que se publican, en contratos/eventos/. Las pruebas de
//     integración validan el outbox contra ellos (Validador).
//   - Proto: el gRPC propio y el de Catálogo y Organización (cliente de
//     SolicitarSnapshots) en contratos/proto/, la fuente de los stubs (task
//     proto:gen).
//   - GraphQL: el SDL del subgrafo en contratos/graphql/ (task gql:gen).
package contratos

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/santhosh-tekuri/jsonschema/v6"
)

// Manifiesto: "<sha256>  <ruta relativa>" por línea, ordenado.
const Manifiesto = "MANIFIESTO.sha256"

// Copia describe qué se copia de un directorio de contratos: archivos con
// Sufijo bajo las rutas de Incluir (relativas, con "/"; una que termina en
// "/" incluye los archivos de ese directorio, sin subdirectorios).
type Copia struct {
	Nombre  string // para los mensajes: "eventos", "proto", "SDL"
	Sync    string // tarea que regenera la copia
	Sufijo  string
	Incluir []string
}

// Eventos que consume y publica Inventario.
var Eventos = Copia{
	Nombre: "eventos", Sync: "task contratos:sync", Sufijo: ".json",
	Incluir: []string{
		"_comun/", "_tipos/catalogo.v1.schema.json", "_tipos/organizacion.v1.schema.json", "_tipos/inventario.v1.schema.json",
		"_tipos/ventas.v1.schema.json", "_tipos/compras.v1.schema.json", "_tipos/facturacion.v1.schema.json", "_tipos/traslado.v1.schema.json",
		"catalogo/ProductoRegistrado.v1.schema.json", "catalogo/ejemplos/ProductoRegistrado.v1.json",
		"catalogo/ProductoActualizado.v1.schema.json", "catalogo/ejemplos/ProductoActualizado.v1.json",
		"catalogo/ProductoDadoDeBaja.v1.schema.json", "catalogo/ejemplos/ProductoDadoDeBaja.v1.json",
		"catalogo/CatalogoSnapshot.v1.schema.json", "catalogo/ejemplos/CatalogoSnapshot.v1.json",
		"organizacion/EstablecimientoActualizado.v1.schema.json", "organizacion/ejemplos/EstablecimientoActualizado.v1.json",
		"organizacion/ModulosEmpresaActualizados.v1.schema.json", "organizacion/ejemplos/ModulosEmpresaActualizados.v1.json",
		"organizacion/UsuarioEmpresaRegistrado.v1.schema.json", "organizacion/ejemplos/UsuarioEmpresaRegistrado.v1.json",
		"organizacion/UsuarioEmpresaActualizado.v1.schema.json", "organizacion/ejemplos/UsuarioEmpresaActualizado.v1.json",
		"organizacion/UsuarioEmpresaDesactivado.v1.schema.json", "organizacion/ejemplos/UsuarioEmpresaDesactivado.v1.json",
		"organizacion/OrganizacionSnapshot.v1.schema.json", "organizacion/ejemplos/OrganizacionSnapshot.v1.json",
		"inventario/MovimientoInventarioRegistrado.v1.schema.json", "inventario/StockActualizado.v1.schema.json",
		"inventario/StockBajoMinimo.v1.schema.json", "inventario/LoteActualizado.v1.schema.json",
		"inventario/StockReservado.v1.schema.json", "inventario/StockInsuficiente.v1.schema.json",
		"inventario/ReservaLiberada.v1.schema.json", "inventario/StockDescontado.v1.schema.json",
		"inventario/DescuadreInventario.v1.schema.json", "inventario/ReversionIngresoRechazada.v1.schema.json",
		"inventario/TransferenciaRegistrada.v1.schema.json", "inventario/EstadoInventarioActualizado.v1.schema.json",
		"inventario/InventarioSnapshot.v1.schema.json",
		"ventas/VentaPorConfirmar.v1.schema.json", "ventas/ejemplos/VentaPorConfirmar.v1.json",
		"ventas/VentaConfirmada.v1.schema.json", "ventas/ejemplos/VentaConfirmada.v1.json",
		"ventas/VentaAnulada.v1.schema.json", "ventas/ejemplos/VentaAnulada.v1.json",
		"compras/IngresoMercaderiaRegistrado.v1.schema.json", "compras/ejemplos/IngresoMercaderiaRegistrado.v1.json",
		"compras/IngresoMercaderiaRevertido.v1.schema.json", "compras/ejemplos/IngresoMercaderiaRevertido.v1.json",
		"facturacion/GuiaRemisionEmitida.v1.schema.json", "facturacion/ejemplos/GuiaRemisionEmitida.v1.json",
		"facturacion/GuiaRemisionEstadoCambiado.v1.schema.json", "facturacion/ejemplos/GuiaRemisionEstadoCambiado.v1.json",
	},
}

// Proto: el gRPC propio y el de los servicios que alimentan las réplicas.
var Proto = Copia{
	Nombre: "proto", Sync: "task contratos:sync", Sufijo: ".proto",
	Incluir: []string{"sv/inventario/v1/", "sv/catalogo/v1/", "sv/organizacion/v1/"},
}

// GraphQL: el SDL del subgrafo de lectura (design §4.3, ADR-008).
var GraphQL = Copia{
	Nombre: "SDL", Sync: "task contratos:sync", Sufijo: ".graphql",
	Incluir: []string{"inventario.graphql"},
}

func (c Copia) incluido(rel string) bool {
	if !strings.HasSuffix(rel, c.Sufijo) {
		return false
	}
	for _, p := range c.Incluir {
		if rel == p || (strings.HasSuffix(p, "/") && strings.HasPrefix(rel, p) && !strings.Contains(rel[len(p):], "/")) {
			return true
		}
	}
	return false
}

// Archivos lista los archivos incluidos bajo dir (rutas relativas, ordenadas).
func (c Copia) Archivos(dir string) ([]string, error) {
	var out []string
	err := filepath.WalkDir(dir, func(ruta string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, err := filepath.Rel(dir, ruta)
		if err != nil {
			return err
		}
		if rel = filepath.ToSlash(rel); c.incluido(rel) {
			out = append(out, rel)
		}
		return nil
	})
	slices.Sort(out)
	return out, err
}

// Copiar reemplaza destino con los archivos de origen y escribe el
// manifiesto.
func (c Copia) Copiar(origen, destino string) error {
	archivos, err := c.Archivos(origen)
	if err != nil {
		return fmt.Errorf("contratos: listar %s: %w", origen, err)
	}
	if len(archivos) == 0 {
		return fmt.Errorf("contratos: %s no tiene %s para inventario", origen, c.Nombre)
	}
	if err := os.RemoveAll(destino); err != nil {
		return err
	}
	if err := os.MkdirAll(destino, 0o750); err != nil {
		return err
	}
	// os.Root: las rutas relativas no pueden salir de origen ni de destino.
	src, err := os.OpenRoot(origen)
	if err != nil {
		return err
	}
	defer func() { _ = src.Close() }()
	dst, err := os.OpenRoot(destino)
	if err != nil {
		return err
	}
	defer func() { _ = dst.Close() }()
	var man bytes.Buffer
	for _, rel := range archivos {
		b, err := src.ReadFile(rel)
		if err != nil {
			return err
		}
		if err := dst.MkdirAll(path.Dir(rel), 0o750); err != nil {
			return err
		}
		if err := dst.WriteFile(rel, b, 0o600); err != nil {
			return err
		}
		suma := sha256.Sum256(b)
		fmt.Fprintf(&man, "%s  %s\n", hex.EncodeToString(suma[:]), rel)
	}
	return dst.WriteFile(Manifiesto, man.Bytes(), 0o600)
}

// Verificar comprueba que la copia de dir cumple su manifiesto: mismos
// archivos y mismos SHA-256.
func (c Copia) Verificar(dir string) error {
	esperados, err := c.Manifiesto(dir)
	if err != nil {
		return err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	archivos, err := c.Archivos(dir)
	if err != nil {
		return err
	}
	var errs []error
	for _, rel := range archivos {
		b, err := root.ReadFile(rel)
		if err != nil {
			return err
		}
		suma := sha256.Sum256(b)
		switch esperada, ok := esperados[rel]; {
		case !ok:
			errs = append(errs, fmt.Errorf("%s no está en el manifiesto", rel))
		case esperada != hex.EncodeToString(suma[:]):
			errs = append(errs, fmt.Errorf("%s: SHA-256 distinto del manifiesto", rel))
		}
		delete(esperados, rel)
	}
	for rel := range esperados {
		errs = append(errs, fmt.Errorf("%s falta en la copia", rel))
	}
	if len(errs) > 0 {
		return fmt.Errorf("contratos: copia de %s alterada (ejecutar `%s`): %w", c.Nombre, c.Sync, errors.Join(errs...))
	}
	return nil
}

// Manifiesto lee el manifiesto de la copia de dir: ruta relativa → SHA-256.
func (c Copia) Manifiesto(dir string) (map[string]string, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, fmt.Errorf("contratos: %w (ejecutar `%s`)", err, c.Sync)
	}
	defer func() { _ = root.Close() }()
	man, err := root.ReadFile(Manifiesto)
	if err != nil {
		return nil, fmt.Errorf("contratos: %w (ejecutar `%s`)", err, c.Sync)
	}
	esperados := map[string]string{}
	sc := bufio.NewScanner(bytes.NewReader(man))
	for sc.Scan() {
		suma, rel, ok := strings.Cut(sc.Text(), "  ")
		if !ok {
			return nil, fmt.Errorf("contratos: línea de manifiesto inválida %q", sc.Text())
		}
		esperados[rel] = suma
	}
	return esperados, sc.Err()
}

// Validador compila los esquemas de los eventos que publica Inventario.
type Validador struct {
	dir string
	c   *jsonschema.Compiler
}

// NuevoValidador verifica la copia de dir y prepara el compilador (draft
// 2020-12, con format).
func NuevoValidador(dir string) (*Validador, error) {
	if err := Eventos.Verificar(dir); err != nil {
		return nil, err
	}
	c := jsonschema.NewCompiler()
	c.DefaultDraft(jsonschema.Draft2020)
	c.AssertFormat()
	return &Validador{dir: dir, c: c}, nil
}

// Validar valida el sobre JSON de un evento contra el esquema de su type
// (pe.sisventas.<contexto>.<Evento>.v<N> →
// <contexto>/<Evento>.v<N>.schema.json).
func (v *Validador) Validar(tipo string, sobre []byte) error {
	partes := strings.Split(tipo, ".")
	if len(partes) != 5 || partes[0] != "pe" || partes[1] != "sisventas" {
		return fmt.Errorf("contratos: type %q inválido", tipo)
	}
	abs, err := filepath.Abs(filepath.Join(v.dir, partes[2], partes[3]+"."+partes[4]+".schema.json"))
	if err != nil {
		return err
	}
	esquema, err := v.c.Compile(abs)
	if err != nil {
		return fmt.Errorf("contratos: compilar esquema de %s: %w", tipo, err)
	}
	inst, err := jsonschema.UnmarshalJSON(bytes.NewReader(sobre))
	if err != nil {
		return err
	}
	return esquema.Validate(inst)
}
