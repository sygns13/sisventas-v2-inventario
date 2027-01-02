package aplicacion

import (
	"context"

	"github.com/google/uuid"

	"github.com/sygns13/sisventas-v2-inventario/internal/dominio"
)

// MsgCodigoLoteDuplicado: código repetido para el producto en el establecimiento.
const MsgCodigoLoteDuplicado = "Ya existe un lote con ese código para el producto en el establecimiento."

// ModificarLote aplica PUT /lotes/{id} (H-INV-07): código y vencimiento. El
// establecimiento que se exige es el del lote.
func (s *Servicio) ModificarLote(ctx context.Context, actor string, id uuid.UUID, version int, d dominio.DatosLote) (dominio.Lote, error) {
	errs := dominio.Errores{}
	codigo, vence := dominio.ValidarLote(errs, "", d)
	if err := errs.Err(); err != nil {
		return dominio.Lote{}, err
	}
	var res dominio.Lote
	err := s.enTx(ctx, func(tx Tx, _ EstadoInventario) error {
		actual, err := tx.LoteParaActualizar(ctx, id)
		if err != nil {
			return err
		}
		if err := exigirAsignados(ctx, tx, actor, actual.EstablecimientoID); err != nil {
			return err
		}
		if actual.Version != version {
			return dominio.ErrVersion
		}
		nuevo, cambio := actual.Modificar(codigo, vence)
		if res = nuevo; !cambio {
			return nil
		}
		c := CodigoLote{ProductoID: nuevo.ProductoID, Codigo: codigo}
		enUso, err := tx.CodigosLoteEnUso(ctx, nuevo.EstablecimientoID, []CodigoLote{c}, id)
		if err != nil {
			return err
		}
		if enUso[c] {
			return dominio.Validacion("codigo", MsgCodigoLoteDuplicado)
		}
		return guardarLotes(ctx, tx, []dominio.Lote{nuevo})
	})
	return res, err
}

// OrdenarLotes aplica PUT /lotes/orden: ids son todos los lotes activos del
// producto en el establecimiento, en el orden en que deben salir.
func (s *Servicio) OrdenarLotes(ctx context.Context, actor string, establecimiento, producto uuid.UUID, ids []uuid.UUID) error {
	errs := dominio.Errores{}
	switch n := len(ids); {
	case n == 0:
		errs.Agregar("loteIds", "Debe tener al menos un lote.")
	case n > maxLineas:
		errs.Agregar("loteIds", "Tiene demasiados lotes.")
	case len(unicos(ids)) != n:
		errs.Agregar("loteIds", "Tiene lotes repetidos.")
	}
	if err := errs.Err(); err != nil {
		return err
	}
	return s.enTx(ctx, func(tx Tx, _ EstadoInventario) error {
		deLotes, err := tx.EstablecimientosDeLotes(ctx, ids)
		if err != nil {
			return err
		}
		if err := exigirAsignados(ctx, tx, actor, append(deLotes, establecimiento)...); err != nil {
			return err
		}
		errs := dominio.Errores{}
		_, existe, err := tx.EstablecimientoActivo(ctx, establecimiento)
		if err != nil {
			return err
		}
		if !existe {
			errs.Agregar("establecimientoId", "El establecimiento no existe.")
		}
		ps, err := tx.Productos(ctx, []uuid.UUID{producto})
		if err != nil {
			return err
		}
		if _, ok := ps[producto]; !ok {
			errs.Agregar("productoId", msgNoExisteProducto)
		}
		if err := errs.Err(); err != nil {
			return err
		}
		actuales, err := tx.LotesActivosParaActualizar(ctx, establecimiento, producto)
		if err != nil {
			return err
		}
		posicion := make(map[uuid.UUID]int, len(ids))
		for i, id := range ids {
			posicion[id] = i + 1
		}
		var cambiados []dominio.Lote
		for _, l := range actuales {
			orden, ok := posicion[l.ID]
			if !ok || len(actuales) != len(ids) {
				return dominio.Validacion("loteIds", "Debe traer todos los lotes activos del producto en el establecimiento, y solo esos.")
			}
			if l.Orden != orden {
				l.Orden = orden
				l.Version++
				cambiados = append(cambiados, l)
			}
		}
		if len(actuales) == 0 {
			return dominio.Validacion("loteIds", "El producto no tiene lotes activos en el establecimiento.")
		}
		return guardarLotes(ctx, tx, cambiados)
	})
}

// DesactivarLote aplica POST /lotes/{id}/desactivar; repetirlo no hace nada.
func (s *Servicio) DesactivarLote(ctx context.Context, actor string, id uuid.UUID) error {
	return s.enTx(ctx, func(tx Tx, _ EstadoInventario) error {
		l, err := tx.LoteParaActualizar(ctx, id)
		if err != nil {
			return err
		}
		if err := exigirAsignados(ctx, tx, actor, l.EstablecimientoID); err != nil || !l.Activo {
			return err
		}
		errs := dominio.Errores{}
		if l.Reservado > 0 {
			errs.Agregar("reservado", "El lote tiene unidades reservadas por ventas en curso.")
		}
		if l.Fisico > 0 {
			errs.Agregar("fisico", "El lote tiene existencias: primero retírelas o ajústelas.")
		}
		if err := errs.Err(); err != nil {
			return err
		}
		l.Activo = false
		l.Version++
		return guardarLotes(ctx, tx, []dominio.Lote{l})
	})
}

func guardarLotes(ctx context.Context, tx Tx, ls []dominio.Lote) error {
	if len(ls) == 0 {
		return nil
	}
	if err := tx.GuardarLotes(ctx, ls); err != nil {
		return err
	}
	return publicar(ctx, tx, eventosLote(ls))
}
