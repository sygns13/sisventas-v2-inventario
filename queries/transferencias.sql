-- Transferencias y su guía de remisión (07-inventario T6). Corren en la transacción del tenant: RLS filtra.

-- name: Establecimientos :many
SELECT id, codigo_sunat, nombre, direccion, ubigeo FROM r_establecimientos WHERE id = ANY(@ids::uuid[]);

-- name: FacturacionActiva :one
SELECT facturacion_on FROM estado_tenant;

-- name: GuiaParaActualizar :one
SELECT guia FROM documentos_movimiento WHERE id = @id AND tipo = 'TRANSFERENCIA' FOR UPDATE;

-- name: GuardarGuia :execrows
UPDATE documentos_movimiento SET guia = @guia::jsonb WHERE id = @id;
