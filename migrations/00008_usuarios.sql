-- Establecimientos asignados a cada usuario, réplica de Organización (07-inventario T11; H-INV-11, INV-R9).

-- +goose Up

-- Solo lo necesario para decidir: ni nombres ni roles (los roles salen del token).
CREATE TABLE r_usuarios (
  tenant_id              uuid NOT NULL,
  usuario_id             text NOT NULL,                                   -- sub del IdP
  todos_establecimientos boolean NOT NULL,
  activo                 boolean NOT NULL,
  version                integer NOT NULL CHECK (version >= 1),
  PRIMARY KEY (tenant_id, usuario_id)
);
SELECT plataforma.habilitar_rls('r_usuarios');

-- Sin FK a r_establecimientos: el evento del usuario puede llegar antes que el del establecimiento.
CREATE TABLE r_usuario_establecimientos (
  tenant_id          uuid NOT NULL,
  usuario_id         text NOT NULL,
  establecimiento_id uuid NOT NULL,
  PRIMARY KEY (tenant_id, usuario_id, establecimiento_id),
  FOREIGN KEY (tenant_id, usuario_id) REFERENCES r_usuarios (tenant_id, usuario_id)
);
SELECT plataforma.habilitar_rls('r_usuario_establecimientos');

-- +goose Down
DROP TABLE r_usuario_establecimientos;
DROP TABLE r_usuarios;
