-- Saga de venta (07-inventario T4). Corren en la transacción de la inbox o en la del job, con el tenant fijado.
-- Orden de los bloqueos: venta → reserva → existencias → lotes.

-- Serializa los eventos de una misma venta: su primera reserva aún no tiene fila que bloquear.
-- name: BloquearVenta :exec
SELECT pg_advisory_xact_lock(hashtextextended(@venta_id::text, 0));

-- name: UltimaReservaParaActualizar :one
SELECT * FROM reservas WHERE venta_id = @venta_id ORDER BY creado_en DESC, id DESC LIMIT 1 FOR UPDATE;

-- SKIP LOCKED: si otra réplica del job o su confirmación ya la tomó, no hay nada que hacer.
-- name: ReservaVencidaParaActualizar :one
SELECT * FROM reservas WHERE id = @id AND estado = 'VIGENTE' AND expira_en <= @hasta FOR UPDATE SKIP LOCKED;

-- name: LineasDeReserva :many
SELECT linea_id, producto_id, establecimiento_id, lote_id, cantidad_base FROM reserva_lineas WHERE reserva_id = @reserva_id ORDER BY linea_id, lote_id;

-- name: InsertarReserva :exec
INSERT INTO reservas (id, tenant_id, venta_id, estado, motivo_liberacion, expira_en, creado_en)
VALUES (@id, @tenant_id, @venta_id, @estado, @motivo_liberacion, @expira_en, @creado_en);

-- name: InsertarLineasReserva :exec
INSERT INTO reserva_lineas (reserva_id, tenant_id, linea_id, producto_id, establecimiento_id, lote_id, cantidad_base)
SELECT @reserva_id::uuid, @tenant_id::uuid, l.linea_id, l.producto_id, l.establecimiento_id, l.lote_id, l.cantidad_base
  FROM jsonb_to_recordset(@lineas::jsonb) AS l(linea_id text, producto_id uuid, establecimiento_id uuid, lote_id uuid, cantidad_base numeric);

-- name: CerrarReserva :execrows
UPDATE reservas SET estado = @estado, motivo_liberacion = @motivo_liberacion WHERE id = @id AND estado = 'VIGENTE';

-- name: DocumentosDeVenta :many
SELECT id, tipo, establecimiento_id, referencia_numero, creado_en FROM documentos_movimiento
 WHERE referencia_tipo = 'VENTA' AND referencia_id = @venta_id::text AND tipo IN ('VENTA', 'REVERSION');

-- registrado_en = creado_en del documento: así solo se lee su partición.
-- name: SalidasDeVenta :many
SELECT producto_id, lote_id, cantidad_base, costo_unitario, unidad_origen_id, cantidad_origen, factor FROM movimientos
 WHERE documento_id = @documento_id AND registrado_en = @registrado_en AND tipo = 'SALIDA_VENTA' ORDER BY id;

-- name: OmitirEvento :exec
INSERT INTO eventos_omitidos (event_id, tenant_id, tipo) VALUES (@event_id, @tenant_id, @tipo) ON CONFLICT DO NOTHING;

-- De todas las empresas (SECURITY DEFINER, 00003): fuera de una transacción de tenant.
-- name: ReservasVencidas :many
SELECT tenant_id::uuid AS tenant_id, id::uuid AS id FROM inventario_reservas_vencidas(@hasta::timestamptz, @maximo::integer);

-- name: ReservasVigentes :one
SELECT inventario_reservas_vigentes()::bigint AS total;
