-- Réplicas de Catálogo (04) y Organización (03) (07-inventario design §2, H-INV-10). Cada fila guarda la versión de
-- su entidad y solo la reemplaza una mayor, venga de un evento o de un snapshot (ADR-015).

-- +goose Up
CREATE TABLE r_productos (
  tenant_id      uuid NOT NULL,
  id             uuid NOT NULL,
  codigo         text NOT NULL,
  nombre         text NOT NULL,
  controla_lotes boolean NOT NULL,
  stock_minimo   numeric(18,6) CHECK (stock_minimo >= 0),                 -- unidad base
  categoria_id   uuid NOT NULL,
  marca_id       uuid,
  activo         boolean NOT NULL,
  version        integer NOT NULL CHECK (version >= 1),
  PRIMARY KEY (tenant_id, id)
);
SELECT plataforma.habilitar_rls('r_productos');

CREATE TABLE r_producto_unidades (
  tenant_id    uuid NOT NULL,
  id           uuid NOT NULL,                                             -- ProductoUnidad.id
  producto_id  uuid NOT NULL,
  nombre       text NOT NULL,
  abreviatura  text NOT NULL,
  codigo_sunat text NOT NULL,                                             -- catálogo SUNAT 03 (para la GRE)
  factor       numeric(18,6) NOT NULL CHECK (factor > 0),
  es_base      boolean NOT NULL,
  activo       boolean NOT NULL,
  PRIMARY KEY (tenant_id, id),
  FOREIGN KEY (tenant_id, producto_id) REFERENCES r_productos (tenant_id, id)
);
CREATE INDEX r_producto_unidades_producto ON r_producto_unidades (tenant_id, producto_id);
CREATE UNIQUE INDEX r_producto_unidades_base ON r_producto_unidades (tenant_id, producto_id) WHERE es_base;
SELECT plataforma.habilitar_rls('r_producto_unidades');

CREATE TABLE r_establecimientos (
  tenant_id    uuid NOT NULL,
  id           uuid NOT NULL,
  codigo       text NOT NULL,
  codigo_sunat text NOT NULL,                                             -- establecimiento anexo (para la GRE)
  nombre       text NOT NULL,
  direccion    text NOT NULL,
  ubigeo       text NOT NULL,
  es_almacen   boolean NOT NULL,
  activo       boolean NOT NULL,
  version      integer NOT NULL CHECK (version >= 1),
  PRIMARY KEY (tenant_id, id)
);
SELECT plataforma.habilitar_rls('r_establecimientos');

-- +goose Down
DROP TABLE r_establecimientos;
DROP TABLE r_producto_unidades;
DROP TABLE r_productos;
