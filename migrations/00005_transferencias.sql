-- Transferencias con guía de remisión opcional (07-inventario T6; H-INV-06).

-- +goose Up

-- documentos_movimiento.guia: estado, serie, numero, guiaId, version (la de la guía en Facturación, para descartar
-- eventos viejos) y datosTraslado.
ALTER TABLE documentos_movimiento
  ADD CONSTRAINT documentos_guia_estado CHECK (guia IS NULL OR COALESCE(guia->>'estado', '') IN ('PENDIENTE', 'ACEPTADA', 'RECHAZADA'));

-- Módulo de facturación electrónica: sin él no se pide la guía. NULL = aún no se conoce (se trata como encendido): se
-- llena con el siguiente evento de Organización o con `inventario replicas`. Lleva su propia versión porque un snapshot
-- no siempre avanza modulo_version (R593).
ALTER TABLE estado_tenant
  ADD COLUMN facturacion_on boolean,
  ADD COLUMN facturacion_version integer NOT NULL DEFAULT 0 CHECK (facturacion_version >= 0);

-- +goose Down
ALTER TABLE estado_tenant DROP COLUMN facturacion_version, DROP COLUMN facturacion_on;
ALTER TABLE documentos_movimiento DROP CONSTRAINT documentos_guia_estado;
