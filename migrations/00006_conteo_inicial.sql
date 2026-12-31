-- Módulo apagado y conteo inicial (07-inventario T7; H-INV-09, ADR-014).

-- +goose Up

-- Una fila por establecimiento con el conteo en curso ya cerrado; los que faltan son los activos sin fila. Una
-- reactivación borra las del ciclo anterior.
ALTER TABLE conteo_inicial
  DROP COLUMN cerrado,
  ADD COLUMN cerrado_en  timestamptz NOT NULL DEFAULT now(),
  ADD COLUMN cerrado_por text;

-- Qué se contó en el ciclo en curso y cuándo: por lote si el producto los controla. El kardex no basta: contar sin
-- diferencia no genera movimiento (R604).
CREATE TABLE conteo_inicial_lineas (
  tenant_id          uuid NOT NULL,
  establecimiento_id uuid NOT NULL,
  producto_id        uuid NOT NULL,
  lote_id            uuid,
  contado_en         timestamptz NOT NULL,
  CONSTRAINT conteo_inicial_lineas_unica UNIQUE NULLS NOT DISTINCT (tenant_id, establecimiento_id, producto_id, lote_id),
  FOREIGN KEY (tenant_id, lote_id) REFERENCES lotes (tenant_id, id)
);
SELECT plataforma.habilitar_rls('conteo_inicial_lineas');

-- Qué stock habría cambiado un evento omitido, para avisar de lo que se movió después de contarlo (R616).
-- referencia_id: la venta o la compra. Sin productos: el evento no movía stock.
ALTER TABLE eventos_omitidos
  ADD COLUMN referencia_id      uuid,
  ADD COLUMN establecimiento_id uuid,
  ADD COLUMN productos          uuid[],
  ADD CONSTRAINT eventos_omitidos_productos CHECK ((establecimiento_id IS NULL) = (productos IS NULL));
CREATE INDEX eventos_omitidos_referencia ON eventos_omitidos (tenant_id, referencia_id) WHERE productos IS NOT NULL;
CREATE INDEX eventos_omitidos_stock ON eventos_omitidos (tenant_id, establecimiento_id, recibido_en) WHERE productos IS NOT NULL;

-- +goose Down
DROP INDEX eventos_omitidos_stock;
DROP INDEX eventos_omitidos_referencia;
ALTER TABLE eventos_omitidos
  DROP CONSTRAINT eventos_omitidos_productos, DROP COLUMN productos, DROP COLUMN establecimiento_id, DROP COLUMN referencia_id;
DROP TABLE conteo_inicial_lineas;
ALTER TABLE conteo_inicial
  DROP COLUMN cerrado_por, DROP COLUMN cerrado_en, ADD COLUMN cerrado boolean NOT NULL DEFAULT false;
