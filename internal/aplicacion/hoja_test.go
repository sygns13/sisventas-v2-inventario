package aplicacion

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sygns13/sisventas-v2-inventario/internal/dominio"
)

// Un documento con maxMovimientos, todos del mayor tamaño posible, cabe en un
// mensaje de NATS (max_payload 1 MB) con margen para el sobre y el motivo.
func TestMaxMovimientos_CabeEnUnMensaje(t *testing.T) {
	n := dominio.MaxDecimal
	id := uuid.New()
	d := dominio.Documento{ID: id, Tipo: dominio.IngresoLibre}
	for range maxMovimientos {
		d.Movimientos = append(d.Movimientos, dominio.Movimiento{
			ID: id, Tipo: dominio.ReversionVenta, ProductoID: id, EstablecimientoID: id, LoteID: &id, Cantidad: -n, Saldo: n, Costo: &n,
			PromedioResultante: &n, Origen: &dominio.Origen{UnidadID: id, Cantidad: n, Factor: n}, FechaNegocio: "2026-12-30",
			RegistradoEn: time.Date(2026, 12, 30, 15, 4, 5, 123456000, time.UTC),
		})
	}
	b, err := json.Marshal(VistaDocumento(d))
	if err != nil {
		t.Fatal(err)
	}
	if limite := 1<<20 - 8<<10; len(b) > limite {
		t.Fatalf("%d bytes, máximo %d", len(b), limite)
	}
	t.Logf("%d bytes", len(b))
}
