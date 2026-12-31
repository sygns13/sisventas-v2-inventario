# CLAUDE.md — sisventas-v2/inventario

Guía para Claude Code en este repo. Spec: [`../../.specs/07-inventario/`](../../.specs/07-inventario/) (requirements, design, tasks). Reglas generales y ADR: `../../.specs/README.md`, `../../.specs/adr/`. Generado desde `plataforma/templates/go-service` (01-plataforma T7).

## Qué es

Servicio Go `inventario` de la v2: REST bajo `/api/inventario` detrás de Traefik, PostgreSQL propio (database `inventario`, RLS por tenant), eventos por outbox → NATS (stream `INVENTARIO`). Dueño de existencias, lotes, reservas, kardex, transferencias y el estado del inventario por empresa. Hecho (T2): esquema, réplicas de Catálogo y Organización, job de particiones y contratos. Hecho (T3): movimientos libres, ajustes por conteo y lotes por REST. Hecho (T4): saga de venta (reserva, confirmación, expiración y reingreso). Hecho (T5): ingreso y reversión de compras. Hecho (T6): transferencias y guía de remisión. Hecho (T7): conteo inicial y estado del inventario. gRPC y GraphQL en T8.

## Comandos

Requisitos: Go 1.26, Docker, `task`; repos hermanos `../libs-go` (go.mod: `replace`) y `../plataforma` (`.env`, `versions.env`, stack local).

- `task build` — `go build ./...`
- `task test` — unitarias (`go test -short ./...`). **Una sola prueba:** `task test -- -run TestReplicas ./cmd/inventario`; de integración, `go test -count=1 -run TestINVR2 ./test/integracion`.
- `task test:integracion` — todas, con PostgreSQL y NATS en Testcontainers (`test/integracion`). `task test:race` — con `-race` en contenedor.
- Carrera INV-NF2: `go test -count=1 -run TestINVNF2 ./test/integracion` (100 rondas; `SV_CARRERA_RONDAS` la cambia). El límite de tiempo de INV-NF1 (`-run TestINVNF1`) no se exige con `-race`.
- `task lint` — golangci-lint en contenedor (`.golangci.yml`); `gofmt -l .`
- `task sqlc` — regenera `internal/adaptadores/pg/sqlc` desde `queries/*.sql` y `migrations/` (versionar el resultado).
- `task contratos:sync` — copia de `../contratos` los eventos que se consumen y los proto de Catálogo y Organización, con manifiesto SHA-256; luego `task proto:gen` (stubs). `task contratos:verificar`.
- `task up` — construye la imagen y levanta el servicio; con todo lo que necesita, `task up:inventario` en `../plataforma`. Logs: `task logs`.
- `task replicas -- -tenant <uuid>` — pide los *snapshots* de esas empresas a Organización y Catálogo; las réplicas se llenan por eventos. Repetirlo es seguro.
- `task e2e` — contra el stack: 401 en el borde; 404, 403 y 422 del servicio, y réplicas de una empresa **borradas y recargadas** desde los *snapshots*, iguales al origen. Requiere `task up:inventario`, los usuarios sintéticos (`task k6 -- semilla.js` en `../identidad`) y una empresa en Organización (`SV_E2E_TENANT`; por defecto, la última).
- `gitleaks detect` — escaneo de secretos.

## Arquitectura (hexagonal, 01-plataforma design §6)

- `cmd/inventario/main.go`: wiring. Config `SV_*` (`config.Load`) y `SV_IDP_*` (`auth.Config`), `obs.Setup`, verificador JWT (`auth.NewVerifier`; `auth.Check` en `/health/ready`), `datos.Migrate` (rol `_owner`; primero las de plataforma de libs-go), pools `_app` (RLS) y `_relay` (outbox), **dos** conexiones NATS (relay y consumidores, R86), `httpx`, `eventos.RunRelay`, consumidores y job de particiones. Subcomandos: `salud` (healthcheck; distroless, sin shell) y `replicas` (`replicas.go`; solo él usa `SV_CATALOGO_GRPC`, `SV_ORGANIZACION_GRPC` y la cuenta `svc-inventario`).
- `internal/dominio`: reglas puras (decimales de 6 posiciones, costo promedio, motivos, reparto de lotes: orden → FEFO sin vencidos). `internal/aplicacion`: casos de uso y puertos. Un comando bloquea primero las existencias (por producto) y luego los lotes (por producto e id), en ese orden siempre (INV-NF3); acumula los cambios en una `hoja` y escribe kardex, existencias, lotes y outbox en una tx. Máximo 1500 movimientos por documento (1 MB de NATS).
- `internal/aplicacion/ventas.go`: saga de venta. Orden de los bloqueos: venta (candado de aviso) → reserva → existencias → lotes. Una reserva por intento; la última fila de `reservas` es el estado de la venta (`CONSUMIDA` = ya se descontó; `LIBERADA` por `ANULADA` = ya no se descuenta), y así toleran los eventos repetidos o en desorden. `FALTANTE_VENTA` no mueve el físico: **excluirlo al sumar el kardex** (R608). Los reingresos salen del kardex, no del evento. Una reserva vencida o de otras líneas se reemplaza (R617), y al confirmar mandan las líneas del evento (R618): se suelta **en la misma `hoja`** que la nueva, para bloquear una sola vez y en orden.
- `internal/aplicacion/compras.go`: ingreso y reversión de una compra. Orden de los bloqueos: compra (candado de aviso) → existencias → lotes → costos de reposición. Cada `recepcionId` se ingresa y se revierte una sola vez (R620). La reversión sale del kardex, no del evento, y es todo o nada; en `ACTIVO` siempre responde a Compras, con `MovimientoInventarioRegistrado` o `ReversionIngresoRechazada` (R621). Un error de validación es definitivo (DLQ): lo que mejora al reintentar no debe llevar ese tipo.
- `internal/aplicacion/transferencias.go`: salida e ingreso en un documento. Bloquea las existencias por (establecimiento, producto), no por el sentido del traslado, y luego los lotes del origen y los del destino. La guía se guarda en `documentos_movimiento.guia`; sus eventos no tocan el stock.
- `internal/aplicacion/conteo.go`: conteo inicial. El candado es la fila de `estado_tenant`, **antes que cualquier otro**: `Tx.EstadoInventario` la comparte en `INICIALIZANDO`; cerrar y cambiar el módulo la toman entera. Todo evento que se omite dice qué stock habría cambiado (`StockOmitido`): de ahí salen los avisos (R616). Lo contado va en `conteo_inicial_lineas`, no en el kardex.
- `internal/adaptadores/pg`: repositorio sobre sqlc. `EnTx` repite la tx completa ante `40001`/`40P01`: la función que recibe no puede tener efectos fuera de la tx.
- `internal/adaptadores/nats/replicas.go`: consumidores `inventario-catalogo` e `inventario-organizacion` (inbox + efecto en una tx; DLQ `sv.dlq.<durable>`). Solo aplica una versión mayor (R82); un dato fuera de contrato es `eventos.Permanente`. `estado_tenant`: módulo apagado → `APAGADO`; empresa nueva o reactivación → `INICIALIZANDO`; un *snapshot* con el módulo ya encendido no toca nada (R593). Cada cambio de estado publica `EstadoInventarioActualizado`, y cada reactivación borra el conteo anterior. `facturacion_on` lleva su propia versión y sí toma la del *snapshot*; NULL = desconocido, se trata como encendido (en empresas anteriores a T6 se llena con `task replicas`).
- `internal/adaptadores/nats/ventas.go`: un solo consumidor `inventario-ventas` (conserva el orden); corre en la transacción de la inbox (`pg.EnTxDeEvento`, que no repite: ante un conflicto el evento se vuelve a entregar; métricas y logs de lo aplicado, con `eventos.TrasCommit`). Fuera de `ACTIVO`, los eventos van a `eventos_omitidos`.
- `internal/adaptadores/nats/compras.go`: consumidor `inventario-compras`, igual que el de ventas; los demás eventos de Compras no se consumen.
- `internal/adaptadores/nats/guias.go`: consumidor `inventario-facturacion` (estado de la guía de remisión). Ignora las guías de ventas; corre también con el módulo apagado.
- `internal/expiracion`: libera las reservas vencidas (`SV_RESERVA_TTL` 2m, `SV_JOB_EXPIRACION_CADA` 10s). Lista las de todas las empresas con una función `SECURITY DEFINER` que solo devuelve ids y libera cada una en la transacción de su empresa. El reloj es un parámetro (`Liberar`).
- `internal/particiones`: crea las particiones del kardex por adelantado (`SV_JOB_PARTICIONES_INTERVALO` 24h, `SV_JOB_PARTICIONES_MESES` 3) con la función `crear_particion_movimientos`, porque `_app` no tiene DDL.
- `internal/adaptadores/remotos`: gRPC a Catálogo y Organización. `internal/permisos`: `politica.yaml` rol → permisos. `internal/contratos`: qué se copia de `../contratos`.
- `internal/adaptadores/http` (paquete `httpapi`): rutas chi, errores RFC 9457 (`problem`). `Opciones.Autenticacion` = `auth.HTTPMiddleware` (valida el JWT aunque la petición no venga por Traefik) + `RequiereEmpresa`; el tenant sale del token, nunca de `X-Tenant-Id`. Permisos por endpoint: `auth.Require(permisos.Movimientos)`. Pruebas: `libs-go/auth/testkit`.
- `migrations/*.sql` (goose, embebidas): tabla de negocio con `tenant_id uuid NOT NULL`, FK compuestas con `tenant_id` y `SELECT plataforma.habilitar_rls('tabla');`; agregarla a `tablasTenant` en `test/integracion/esquema_test.go` (la prueba lo exige). INV-R2 (sin negativos) son `CHECK` de `existencias` y `lotes`. `movimientos` está particionada por mes (UTC) y es solo de alta; siempre se usa la tabla padre.
- `compose.inventario.yaml`: fragmento incluido por `plataforma/compose.servicios.yaml` (labels de Traefik con `sv-ratelimit@file,sv-forwardauth@file`, en ese orden: `task borde:verificar` en plataforma, R143/R144; redes `sv-edge`/`sv-internal`, DSN y NATS desde `plataforma/.env`, `SV_IDP_ISSUER` público y `SV_IDP_JWKS_URL` interno).
- `Dockerfile`: multi-stage → distroless `nonroot`; libs-go entra como contexto adicional (`--build-context libs-go=../libs-go`).

## Reglas de oro

- No modificar nada fuera de `sisventas-v2/`. El legado (`Angular-Frontend`, `Java-Backend`, `bd`) es solo lectura.
- Sin secretos en git: `.env`, certificados y llaves en `.gitignore`; `gitleaks detect` limpio. No copiar secretos del legado.
- E/S no bloqueante, deadlines y cancelación (ADR-007): todo recibe `ctx` y lo respeta. Multiempresa: tenant del token + RLS (ADR-005); nunca filtrar por un tenant del cuerpo.
- Efectos entre servicios solo por outbox → NATS; consumidores idempotentes (ADR-015).
- Si una decisión no está en la spec o en una ADR aceptada: detenerse y preguntar.
- Rama principal `master`. Una tarea de `tasks.md` = una rama `tarea/<spec>-<Tn>` = un PR. Commits convencionales. Sin merge sin revisión del usuario.
- Al terminar una tarea: marcar la casilla en `.specs/<spec>/tasks.md`, actualizar `trazabilidad.md`/`preguntas.md` si corresponde y este archivo si cambian comandos o convenciones.
