package aplicacion

import (
	"context"
	"fmt"
	"slices"

	"github.com/google/uuid"

	"github.com/sygns13/sisventas-v2-inventario/internal/dominio"
)

// Conteo inicial (H-INV-09, ADR-014). Con el módulo recién encendido el
// inventario está INICIALIZANDO: Ventas no reserva y sus eventos se omiten
// hasta cerrar el conteo de todos los establecimientos activos. El candado es
// el estado del tenant (ver Tx.EstadoInventario): quien cuenta u omite un
// evento lo comparte y quien cierra lo toma entero, así ninguna venta queda sin
// avisar entre la revisión y el cierre.

// maxAvisos que lleva un ErrAvisos; el total va aparte.
const maxAvisos = 500

// MotivoAviso: por qué hay que revisar un producto antes de cerrar.
type MotivoAviso string

// Motivos de un aviso.
const (
	// SinContar: tiene stock de antes de apagar el módulo y nadie lo contó.
	SinContar MotivoAviso = "SIN_CONTAR"
	// MovidoTrasConteo: una venta, una compra o su anulación lo movió después de
	// contarlo, y no se descontó (R616).
	MovidoTrasConteo MotivoAviso = "MOVIDO_TRAS_CONTEO"
)

// AvisoConteo = AvisoConteo del contrato REST.
type AvisoConteo struct {
	EstablecimientoID uuid.UUID   `json:"establecimientoId"`
	ProductoID        uuid.UUID   `json:"productoId"`
	Motivo            MotivoAviso `json:"motivo"`
}

// ErrAvisos: hay productos por revisar; se cierra igual si el usuario los acepta.
type ErrAvisos struct {
	Avisos []AvisoConteo // a lo más maxAvisos
	Total  int
}

func (e *ErrAvisos) Error() string {
	return fmt.Sprintf("conteo inicial: %d productos por revisar", e.Total)
}

// EstadoConteo = ConteoInicial del contrato REST.
type EstadoConteo struct {
	Estado     EstadoInventario `json:"estado"`
	Pendientes []uuid.UUID      `json:"pendientes"`
}

// EstablecimientoConteo: un establecimiento activo y si ya cerró su conteo.
type EstablecimientoConteo struct {
	ID      uuid.UUID
	Cerrado bool
}

// Contado: un producto, o uno de sus lotes, que se acaba de contar.
type Contado struct {
	ProductoID uuid.UUID  `json:"producto_id"`
	LoteID     *uuid.UUID `json:"lote_id"`
}

// EstadoVista = data de EstadoInventarioActualizado.
type EstadoVista struct {
	Estado  EstadoInventario `json:"estado"`
	Version int              `json:"version"`
}

// EventoEstado publica el estado del inventario del tenant.
func EventoEstado(tenant uuid.UUID, estado EstadoInventario, version int) Evento {
	return Evento{Tipo: TipoEstadoActualizado, Agregado: tenant, Version: int64(version), Data: EstadoVista{Estado: estado, Version: version}}
}

// CerrarConteoInicial aplica POST /conteo-inicial/{id}/cerrar. Revisa los avisos
// del establecimiento y, si es el último, los de todos: entre un cierre y otro
// se sigue vendiendo. Con avisos sin aceptar no cierra nada (*ErrAvisos). Al
// cerrar el último, el inventario pasa a ACTIVO.
//
// Repetirlo vuelve a evaluar: si el que faltaba se desactivó, activa.
func (s *Servicio) CerrarConteoInicial(ctx context.Context, actor string, establecimiento uuid.UUID, aceptarAvisos bool) (EstadoConteo, error) {
	var res EstadoConteo
	err := s.repo.EnTx(ctx, func(tx Tx) error {
		estado, err := tx.EstadoInventarioParaActualizar(ctx)
		switch {
		case err != nil:
			return err
		case estado == Apagado:
			return dominio.ErrModuloApagado
		case estado != Inicializando:
			return dominio.ErrSinConteoInicial
		}
		if err := exigirAsignados(ctx, tx, actor, establecimiento); err != nil {
			return err
		}
		activo, existe, err := tx.EstablecimientoActivo(ctx, establecimiento)
		switch {
		case err != nil:
			return err
		case !existe:
			return dominio.ErrNoEncontrado
		case !activo:
			return dominio.Validacion("establecimientoId", "El establecimiento está inactivo: no se cuenta.")
		}
		nuevo, err := tx.CerrarConteoInicial(ctx, establecimiento, actor)
		if err != nil {
			return err
		}
		todos, err := tx.EstablecimientosActivosConteo(ctx)
		if err != nil {
			return err
		}
		pendientes, revisar := []uuid.UUID{}, make([]uuid.UUID, 0, len(todos))
		for _, e := range todos {
			if revisar = append(revisar, e.ID); !e.Cerrado {
				pendientes = append(pendientes, e.ID)
			}
		}
		if len(pendientes) > 0 {
			revisar = slices.DeleteFunc(revisar, func(id uuid.UUID) bool { return !nuevo || id != establecimiento })
		}
		if !aceptarAvisos && len(revisar) > 0 {
			avisos, total, err := tx.AvisosConteoInicial(ctx, revisar, maxAvisos)
			if err != nil {
				return err
			}
			if total > 0 {
				return &ErrAvisos{Avisos: avisos, Total: total}
			}
		}
		if res = (EstadoConteo{Estado: Inicializando, Pendientes: pendientes}); len(pendientes) > 0 {
			return nil
		}
		res.Estado = Activo
		return tx.ActivarInventario(ctx)
	})
	return res, err
}

// marcarInicial registra como contado lo que un ingreso STOCK_INICIAL cargó
// donde no había nada: un lote nuevo solo se crea con un ingreso, así que una
// empresa nueva empieza así. Con stock previo no vale: ese nadie lo contó.
func (h *hoja) marcarInicial(ctx context.Context, tx Tx) error {
	entro := map[uuid.UUID]dominio.Decimal{} // por lote o, sin lotes, por producto
	var contados []Contado
	for _, m := range h.doc.Movimientos {
		clave := m.ProductoID
		if m.LoteID != nil {
			clave = *m.LoteID
		}
		if _, ya := entro[clave]; !ya {
			contados = append(contados, Contado{ProductoID: m.ProductoID, LoteID: m.LoteID})
		}
		entro[clave] += m.Cantidad
	}
	contados = slices.DeleteFunc(contados, func(c Contado) bool {
		if c.LoteID != nil {
			return h.lotes[*c.LoteID].Fisico != entro[*c.LoteID]
		}
		return h.existencias[c.ProductoID].Fisico != entro[c.ProductoID]
	})
	if len(contados) == 0 {
		return nil
	}
	return tx.GuardarLineasConteo(ctx, h.doc.EstablecimientoID, contados, h.doc.CreadoEn)
}
