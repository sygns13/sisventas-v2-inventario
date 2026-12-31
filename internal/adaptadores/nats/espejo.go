package nats

import (
	"github.com/sygns13/sisventas-v2-libs-go/eventos"

	"github.com/sygns13/sisventas-v2-inventario/internal/aplicacion"
)

// EspejoUI: lo que el relay refleja para las suscripciones del frontend
// (H-INV-08; eventos.md §1.1): ui.<tenant>.inventario.stock.<establecimientoId>.
var EspejoUI = eventos.EspejoUI{
	aplicacion.TipoStockActualizado: {
		Tipo: "stock", ID: "establecimientoId", Entidad: "StockEstablecimiento",
		Claves: map[string]string{"establecimientoId": "establecimientoId"},
	},
}
