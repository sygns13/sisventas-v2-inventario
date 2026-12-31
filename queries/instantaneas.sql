-- gRPC interno e InventarioSnapshot (07-inventario T8; design §4.2 y §5). El snapshot corre en REPEATABLE READ.

-- Todas las empresas conocidas (SECURITY DEFINER, 00007): fuera de una transacción de tenant.
-- name: Tenants :many
SELECT inventario_tenants()::uuid AS id;

-- Con el módulo apagado responde igual. Una unidad que no está en la réplica no pudo registrar movimientos.
-- name: ResumenProducto :one
SELECT COALESCE((SELECT sum(e.fisico) FROM existencias e WHERE e.producto_id = @producto_id), 0)::numeric AS fisico_total,
       EXISTS (SELECT 1 FROM movimientos m WHERE m.producto_id = @producto_id) AS tiene_movimientos,
       EXISTS (SELECT 1 FROM reserva_lineas l JOIN reservas r ON r.tenant_id = l.tenant_id AND r.id = l.reserva_id
                WHERE l.producto_id = @producto_id AND r.estado = 'VIGENTE') AS tiene_reservas,
       ARRAY(SELECT u.id FROM r_producto_unidades u WHERE u.producto_id = @producto_id
                AND EXISTS (SELECT 1 FROM movimientos m WHERE m.unidad_origen_id = u.id) ORDER BY u.id)::uuid[] AS unidades;

-- name: EstadoYVersion :one
SELECT estado, version FROM estado_tenant;

-- Páginas por clave: las que siguen a la última leída.
-- name: ExistenciasDesde :many
SELECT e.producto_id, e.establecimiento_id, e.fisico, e.reservado, e.costo_promedio, e.version, p.stock_minimo
  FROM existencias e
  LEFT JOIN r_productos p ON p.tenant_id = e.tenant_id AND p.id = e.producto_id
 WHERE (e.producto_id, e.establecimiento_id) > (@producto_id::uuid, @establecimiento_id::uuid)
 ORDER BY e.producto_id, e.establecimiento_id LIMIT @limite;

-- name: LotesDesde :many
SELECT * FROM lotes WHERE id > @id ORDER BY id LIMIT @limite;

-- name: MovimientosDesde :many
SELECT * FROM movimientos WHERE (registrado_en, id) > (@registrado_en::timestamptz, @id::uuid) ORDER BY registrado_en, id LIMIT @limite;
