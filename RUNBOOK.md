# Runbook — inventario

Operación del servicio `inventario` (07-inventario T10). Spec: `.specs/07-inventario/` (design §3 algoritmos, §4 contratos, §7
configuración). Comandos en PowerShell (Windows) o bash (Linux/CI), desde la raíz de este repo, salvo que se diga otra cosa. URLs
locales: API `https://app.sisventas.localhost/api/inventario`, Grafana `https://grafana.sisventas.localhost`. Contenedor:
`sisventas-v2-inventario-1` (distroless, sin shell: solo `/inventario …`).

- **Códigos de salida:** `task` devuelve 201 cuando falla un comando; `task -x …` devuelve el real.
- **`<uuid>` de un tenant** (= `empresas.id` de Organización):
  `task -d ../plataforma db:psql SVC=organizacion ROL=plataforma -- -c "select id, ruc, razon_social from empresas order by razon_social"`.
- **SQL de un tenant** (con el rol `app` y sin `app.tenant_id` no se ve ninguna fila). En adelante, "SQL de un tenant:
  `<consulta>`" es esto:
  `task -d ../plataforma db:psql SVC=inventario -- -c "select set_config('app.tenant_id','<uuid>',false)" -c "<consulta>"`.
- **El SQL es solo para mirar.** Existencias, lotes, reservas y kardex no se corrigen en la base: cada cambio lleva su movimiento
  y sus eventos, y el kardex es solo de alta. Se corrigen con un ajuste por conteo (§4).

## 1. Levantar el servicio desde cero

Requisitos: Docker, `task` (go-task), `mkcert`, `git`, PowerShell 5.1+ o pwsh, y Go 1.26 para las pruebas.

1. Repos hermanos en una misma carpeta (compose y Taskfiles usan rutas `../`): `plataforma`, `libs-go`, `identidad`, `inventario` y
   los de los fragmentos que incluye `../plataforma/compose.servicios.yaml`. `contratos`, solo para `task contratos:sync`.
2. `task -d ../plataforma setup` (una vez): `.env` con contraseñas al azar y certificado mkcert. Nada va a git. En Linux/CI
   basta `task -d ../plataforma env` y `task -d ../plataforma certs`.
3. En una máquina nueva, primero `task -d ../plataforma up` (crea las redes, R256). Luego `task -d ../plataforma up:inventario`:
   infra, observabilidad, identidad, `organizacion`, `catalogo` e `inventario` (espera `/health/ready`). Las migraciones corren al
   arrancar, con el rol `_owner`. Después de cambiar código: `task up`.
4. Semilla sintética para la e2e (idempotente): `task -d ../identidad k6 -- semilla.js`.
5. Verificar: `docker ps` muestra `sisventas-v2-inventario-1 (healthy)` y `task e2e -- -run 'TestE2E_Flujo$'` pasa.

`TestE2E_Flujo` usa la empresa B de la semilla: enciende sus módulos, cierra el conteo inicial, ingresa un lote, lo transfiere con
guía y retira una parte, primero sin tener asignado el destino (403); hace de Facturación publicando los eventos de la guía. Al terminar deja el stock en 0, da de baja lo que
creó y devuelve los módulos a como estaban. En B quedan el kardex y los documentos.

| Síntoma | Causa / solución |
|---|---|
| `falta plataforma/.env` | `task -d ../plataforma setup` (o `env`) |
| `network sv-internal declared as external, but could not be found` | Máquina nueva: `task -d ../plataforma up` y repetir |
| Linux: 404 o `tls: unrecognized name` por Traefik | Permisos del socket de Docker y de la llave TLS (R257): ver `../organizacion/RUNBOOK.md` §1 |
| El servicio no queda *healthy* | `/health/ready` exige BD, NATS y el JWKS del IdP (ni Catálogo ni Organización): `task logs`; si falta el realm, `task -d ../identidad import` |
| Reinicia al arrancar | El log `terminó con error` dice por qué |
| e2e: `los módulos de B en la réplica` | La réplica no siguió a Organización: §2 |
| e2e: `NATS (¿SV_PUBLICAR_PUERTOS=1?)` | Puertos sin publicar: `SV_PUBLICAR_PUERTOS=1` en `../plataforma/.env` y `task -d ../plataforma up` |

## 2. Réplicas de Catálogo y Organización

Copias propias de productos y unidades (Catálogo), establecimientos, usuarios con sus establecimientos asignados y módulos
(Organización). Se llenan con eventos; una fila solo la
reemplaza una versión mayor. **Cargar o reparar** (servicio nuevo, evento perdido, BD restaurada); repetirlo es seguro:

```powershell
task replicas -- -tenant <uuid>        # uno o varios (-tenant repetible)
```

Muestra `snapshots encolados: organizacion=1 catalogo=N` y las réplicas quedan al día en segundos. `-tenant` es obligatorio: para
todas las empresas, `task snapshots` en `../organizacion` y en `../catalogo` (sesión platform-admin).

| Error de `task replicas` | Qué hacer |
|---|---|
| `NotFound … tenant no encontrado` | El tenant no existe en ese servicio. Catálogo solo conoce a las empresas que ya tienen algún dato suyo |
| Fallo al pedir el token, o sin permiso | Secreto o permisos de `svc-inventario`: §8 y `politica.yaml` de esos servicios |
| No conecta o no responde | Servicio caído: levantarlo y repetir |

- **Un snapshot no cambia el estado del inventario** de una empresa que ya tenía el módulo encendido (R593): reparar réplicas no
  reinicia el conteo inicial.
- **Usuarios (H-INV-11): llenar la réplica antes de dar acceso.** Sin su fila activa, un usuario recibe 403 en todos los comandos y
  consultas por establecimiento. Al desplegar la migración `00008` en un entorno con datos, y después de cargar usuarios sin evento
  (SQL, BD restaurada; la migración del legado pide sola el snapshot): `task snapshots` en `../organizacion`, sin `-tenant` (todas
  las empresas) y, antes de abrir, comprobar que ninguna quedó sin usuarios. Lista las que tienen el módulo encendido y ningún
  usuario activo en la réplica (vacío = todo bien; como superusuario, porque mira todas las empresas):
  `docker exec sisventas-v2-postgres-1 psql -U postgres -d inventario -c "select tenant_id from estado_tenant e where modulo_on and not exists (select 1 from r_usuarios u where u.tenant_id = e.tenant_id and u.activo)"`.
- **Empresas anteriores a `07` T6:** `facturacion_on` vacío = desconocido, y se trata como encendido. Se llena con `task replicas`.

Comprobar una empresa. SQL de un tenant:
`select (select count(*) from r_productos) productos, (select count(*) from r_establecimientos where activo) establecimientos, (select count(*) from r_usuarios where activo) usuarios, (select estado from estado_tenant) estado, (select modulo_on from estado_tenant) modulo, (select facturacion_on from estado_tenant) facturacion`.

## 3. Reservas atascadas

Una venta reserva al emitirse y confirma en menos de 1 s. Sin confirmación, la reserva vence a los 2 min (`SV_RESERVA_TTL`) y un job la
libera en la vuelta siguiente (`SV_JOB_EXPIRACION_CADA`, 10 s). **Síntomas:** "hay N unidades reservadas por ventas en curso" al
ajustar, o disponible menor que el físico sin ventas en curso.

1. Reservas que el job ya debió liberar, de todas las empresas (vacío = todo bien):

   ```powershell
   task -d ../plataforma db:psql SVC=inventario -- -c "select tenant_id, id from inventario_reservas_vencidas(now() - interval '1 minute', 100)"
   ```

2. Según el resultado:

| Qué se ve | Causa | Qué hacer |
|---|---|---|
| Vacío, pero hay stock reservado | Ventas en curso, o la reserva aún no vence | Esperar 2 min. Si se repite, Ventas reserva y no confirma: revisar ese servicio |
| Hay filas y el log repite `expiración de reservas` | El error del log dice la reserva y el motivo | BD sin conexión: se recupera sola. Otro error: es un defecto; guardar el log y los ids |
| Hay filas y el log no dice nada | El job no avanza | `docker restart sisventas-v2-inventario-1`: el job corre al arrancar. Es seguro: una reserva se libera una sola vez |
| Muchas filas que van bajando | El servicio estuvo caído | Esperar: libera hasta 1000 por vuelta |

3. Detalle de una empresa. SQL de un tenant:
   `select id, venta_id, estado, motivo_liberacion, creado_en, expira_en from reservas order by creado_en desc limit 20`.
   `CONSUMIDA` = ya se descontó; `LIBERADA` + `EXPIRADA` = venció; `LIBERADA` + `ANULADA` = la venta se anuló y ya no se descuenta.
4. El reservado debe ser la suma de las reservas vigentes. SQL de un tenant (vacío = cuadra):
   `select e.producto_id, e.establecimiento_id, e.reservado, r.suma from existencias e cross join lateral (select coalesce(sum(l.cantidad_base), 0) suma from reserva_lineas l join reservas v on v.id = l.reserva_id and v.estado = 'VIGENTE' where l.producto_id = e.producto_id and l.establecimiento_id = e.establecimiento_id) r where e.reservado <> r.suma`.
   Con filas es un defecto: guardar el resultado y reportarlo.

**No liberar a mano** con `UPDATE`: dejaría el reservado de existencias y lotes sin cuadrar y a Ventas sin su `ReservaLiberada`. Si la
confirmación llega después de vencida, el servicio descuenta del disponible; si no alcanza, §4.

Métricas: `inventario_reservas_vigentes`, `inventario_reservas_expiradas_total` (si crece, Ventas no confirma a tiempo) e
`inventario_reserva_duracion_seconds_*`.

## 4. Descuadres

**Alerta "Descuadre de inventario":** una venta se confirmó con la reserva vencida y sin stock suficiente. La venta ya tiene número y
no se revierte (R605): se descontó lo que había y la diferencia quedó como `FALTANTE_VENTA`. El log
`venta confirmada sin stock suficiente` trae `venta_id` y `comprobante`.

1. Qué faltó. SQL de un tenant:
   `select d.creado_en, d.referencia_numero, p.codigo, s.codigo as establecimiento, m.cantidad_base from movimientos m join documentos_movimiento d on d.id = m.documento_id join r_productos p on p.id = m.producto_id join r_establecimientos s on s.id = m.establecimiento_id where m.tipo = 'FALTANTE_VENTA' order by d.creado_en desc limit 20`.
2. Contar el producto en ese establecimiento. Si la mercadería salió, el stock del sistema era menor que el real.
3. Registrar lo contado, **después** de esa entrega, con `POST /ajustes` (motivo `CONTEO`; por lote si el producto los controla).
4. Por qué venció la reserva: §3 y el atraso de `inventario-ventas` (§7). Un caso aislado tras una caída es esperable; varios, no.

**El stock no coincide con lo que hay en el almacén** (sin alerta): es un ajuste por conteo normal. Para saber qué lo movió, el kardex
(`movimientos`, GraphQL) o, SQL de un tenant:
`select m.registrado_en, m.tipo, m.cantidad_base, m.saldo_base, d.referencia_numero, d.creado_por from movimientos m join documentos_movimiento d on d.id = m.documento_id where m.producto_id = '<producto>' and m.establecimiento_id = '<establecimiento>' order by m.registrado_en desc limit 50`.

**El kardex no suma el físico, o los lotes no suman la existencia:** no debe pasar. SQL de un tenant (vacío = cuadra):

- kardex; `FALTANTE_VENTA` no movió el físico y no se suma (R608):
  `select e.producto_id, e.establecimiento_id, e.fisico, k.suma from existencias e cross join lateral (select coalesce(sum(m.cantidad_base), 0) suma from movimientos m where m.producto_id = e.producto_id and m.establecimiento_id = e.establecimiento_id and m.tipo <> 'FALTANTE_VENTA') k where e.fisico <> k.suma`;
- lotes:
  `select e.producto_id, e.establecimiento_id, e.fisico, l.suma from existencias e join r_productos p on p.id = e.producto_id and p.controla_lotes cross join lateral (select coalesce(sum(x.fisico), 0) suma from lotes x where x.producto_id = e.producto_id and x.establecimiento_id = e.establecimiento_id) l where e.fisico <> l.suma`.

Con filas es un defecto o alguien escribió en la base: guardar el resultado antes de ajustar nada.

**Una compra no se puede revertir** (`ReversionIngresoRechazada`): `STOCK_INSUFICIENTE` = parte ya se vendió o está reservada;
`INGRESO_NO_REGISTRADO` = esa recepción no está en el kardex (módulo apagado, compra migrada o evento en la DLQ: §7).

## 5. Módulo apagado y conteo inicial

| Estado | Qué pasa |
|---|---|
| `APAGADO` | Los comandos dan 409 "módulo desactivado"; no se muestra stock; los eventos de ventas y compras solo se anotan en `eventos_omitidos` |
| `INICIALIZANDO` | Se puede contar, ingresar y retirar. Ventas **no** reserva y sus eventos se siguen omitiendo |
| `ACTIVO` | Normal |

Encender el módulo (Organización → módulos) deja la empresa en `INICIALIZANDO` y **borra el conteo anterior**. Pasa a `ACTIVO` al cerrar
el conteo de **todos** los establecimientos activos:

1. Contar con `POST /ajustes` e `inicial: true`. Una empresa nueva carga su stock con `POST /movimientos`, `INGRESO_LIBRE` y motivo
   `STOCK_INICIAL`: donde no había nada, vale como conteo.
2. `POST /conteo-inicial/{establecimientoId}/cerrar`, uno por establecimiento. También los que no tienen stock.

| Problema | Causa y salida |
|---|---|
| 409 con `avisos` al cerrar | `SIN_CONTAR`: stock de antes que nadie contó. `MOVIDO_TRAS_CONTEO`: se vendió o compró después de contarlo. Recontar esos productos o cerrar con `aceptarAvisos: true`, que da por bueno lo registrado |
| El aviso sigue tras recontar | El producto tiene varios lotes: vale el que se contó antes. Recontarlos todos |
| Cerré todos y sigue `INICIALIZANDO` | Falta uno (`pendientes` de la respuesta, o la consulta de abajo). Si el que faltaba se desactivó, repetir el cierre de otro ya cerrado (R645) |
| 409 "sin conteo inicial en curso" | El inventario ya está `ACTIVO`. Para corregir stock: ajuste normal, sin `inicial` |
| Nunca pasó a `INICIALIZANDO` al encender | La réplica no recibió el módulo: §2 |

Avance. SQL de un tenant:
`select s.id, s.codigo, s.nombre, c.cerrado_en, c.cerrado_por from r_establecimientos s left join conteo_inicial c on c.establecimiento_id = s.id where s.activo order by s.codigo`.
`cerrado_por` es el `sub` del usuario en Keycloak. En GraphQL: `conteoInicial`, con los avisos.

Qué se omitió mientras tanto. SQL de un tenant:
`select tipo, count(*), min(recibido_en), max(recibido_en) from eventos_omitidos group by tipo`. No se aplica después: lo corrige el conteo.

## 6. Transferencias y guías de remisión

La transferencia mueve el stock al registrarse. La guía la emite Facturación (`11`) y aquí solo se refleja: su estado no toca el stock,
y una transferencia no se deshace; se registra la inversa.

| Estado | Significado |
|---|---|
| `PENDIENTE` sin serie | Facturación aún no la emite. Hasta que exista `11`, queda así |
| `PENDIENTE` con serie | Firmada o enviada; falta la respuesta de SUNAT |
| `ACEPTADA` | Aceptada u observada |
| `RECHAZADA` | Se corrige y se reemite en Facturación con el mismo número; después puede pasar a `ACEPTADA` |

Las pendientes. SQL de un tenant:
`select id, creado_en, guia->>'serie' as serie, guia->>'numero' as numero from documentos_movimiento where guia->>'estado' = 'PENDIENTE' order by creado_en`.
Si en Facturación ya cambió y aquí no: atraso o DLQ de `inventario-facturacion` (§7).

422 en `guia.requerida`: la empresa no tiene facturación electrónica (si sí la tiene, §2).

## 7. Eventos

**Publicados** (stream `INVENTARIO`; lista en design §4). Pendientes de publicar (0 en segundos):

```powershell
task -d ../plataforma db:psql SVC=inventario ROL=relay -- -c "select count(*) as pendientes, min(creado_en) as desde from outbox where publicado_en is null"
```

Si no baja: NATS caído o un subject sin stream. Ver `task logs` y `sv_outbox_errores_total{motivo}`; los streams se recrean con
`task -d ../plataforma nats:streams`. No se pierde nada: el relay sigue solo.

**`InventarioSnapshot`:** solo por gRPC (`SolicitarSnapshots`), con las cuentas de sus consumidores o, en local, `svc-migracion`. No hay
comando de operador hasta que exista un consumidor (R667).

**Consumidos:**

| Consumidor | Stream | Si un evento cae en la DLQ |
|---|---|---|
| `inventario-catalogo`, `inventario-organizacion` | `CATALOGO`, `ORGANIZACION` | No se reenvía: `task replicas` (§2) trae el estado completo |
| `inventario-ventas`, `inventario-compras`, `inventario-facturacion` | `VENTAS`, `COMPRAS`, `FACTURACION` | **Hay que reenviarlo**: nadie más trae ese dato. Hasta entonces, el stock o la guía no lo reflejan |

Un evento que falla 5 veces, o uno que no cumple el contrato al primer intento, va a `sv.dlq.<consumidor>` (stream `DLQ`, 90 días) y dispara
la alerta "Eventos en la DLQ". En `../plataforma` (bash; usa el usuario `admin` de NATS):

```bash
natssh() { docker compose --env-file versions.env --env-file .env --profile infra --profile nats-init run --rm --no-deps -T --entrypoint sh nats-init -c "$1"; }
natssh 'nats consumer info VENTAS inventario-ventas'       # Unprocessed Messages = atraso; Redelivered = reintentos
natssh 'nats stream subjects DLQ'                          # cuántos por consumidor
natssh 'nats stream get DLQ -S sv.dlq.inventario-ventas'   # el último: Sv-Dlq-Motivo, Sv-Dlq-Stream y Sv-Dlq-Secuencia
```

Reenviar, **después** de corregir la causa, con el stream y la secuencia de esas cabeceras:

```bash
reenviar() { natssh "set -e; m=\$(nats stream get $1 $2 --json); s=\$(echo \"\$m\" | jq -r .subject); echo \"\$m\" | jq -r .data | base64 -d | nats pub \"\$s\" --force-stdin --jetstream"; }
reenviar VENTAS 1234
```

Lo reciben todos los consumidores de ese stream; los que ya lo aplicaron lo descartan por su `id`. Inventario tolera el desorden: una
venta ya anulada no se descuenta. El original dura 30 días en su stream; después queda la copia de la DLQ. Si pasó mucho tiempo, el
disponible puede no alcanzar y terminar en un descuadre (§4).

## 8. Rotar el secreto de `svc-inventario`

Solo lo usa `task replicas` (`SV_IDP_CLIENT_INVENTARIO_SECRET` en `../plataforma/.env`). Mismos pasos que `../organizacion/RUNBOOK.md` §5
con esa variable: borrar la línea, `task -d ../plataforma env`, `task -d ../identidad import` y `task up`. El resto del servicio no se ve
afectado. Verificar con `task replicas -- -tenant <uuid>`.

## 9. Diagnóstico y rendimiento

- Logs: `task logs` (los sigue) o `docker logs --since 5m sisventas-v2-inventario-1`. JSON; con el `trace_id` se busca la traza en
  Grafana → Tempo.
- Salud: `docker inspect --format '{{.State.Health.Status}}' sisventas-v2-inventario-1`.
- Métricas (Grafana → Explore → Prometheus, `service_name="inventario"`). Las que cuentan algo que aún no pasó pueden no existir:

| Métrica | Para qué |
|---|---|
| `inventario_reserva_duracion_seconds_*` | INV-NF1: p95 < 50 ms con 50 líneas |
| `inventario_reservas_vigentes`, `inventario_reservas_expiradas_total` | §3 |
| `inventario_descuadres_total` | §4; tiene alerta |
| `inventario_deadlocks_total` | Conflictos que se reintentaron solos. Si crece sin parar, un comando bloquea en otro orden (INV-NF3, `CLAUDE.md`) |
| `sv_outbox_latencia_seconds_*`, `sv_outbox_errores_total`, `sv_eventos_procesados_total`, `sv_eventos_dlq_total` | §7 |
| `http_server_request_duration_seconds_*`, `rpc_server_call_duration_seconds_*` | REST, GraphQL y gRPC |

- **Una consulta se vuelve lenta tras una carga grande:** estadísticas viejas y plan genérico de PostgreSQL (`CLAUDE.md`).
  `ANALYZE` lo confirma, pero el arreglo va en la consulta.
- **Log `particiones del kardex`** con error: el job no pudo crear los meses siguientes (se adelanta 3; reintenta al reiniciar y cada
  24 h). Corregir la causa antes de que empiece un mes sin partición: sus movimientos no se pierden, van a `movimientos_default`, pero
  desde entonces la partición de ese mes ya no se puede crear sin una migración que los mueva.
- **403 inesperado** (también `FORBIDDEN` en GraphQL). El mensaje dice cuál es:
  - "No tiene asignado ese establecimiento": se le asigna en la pantalla de usuarios (Organización); rige en segundos, sin volver a
    iniciar sesión. Ya asignado y sigue: la réplica no siguió a Organización (abajo).
  - "Su usuario no está habilitado en Inventario" y el log `usuario sin perfil activo en la réplica de Organización`, con
    `usuario_id` y el tenant: falta en la réplica o está inactivo.
  - Cualquier otro: el rol no tiene el permiso (`internal/permisos/politica.yaml`).

  Comparar con Organización (`usuarios_empresa.version`). SQL de un tenant:
  `select u.*, array(select establecimiento_id from r_usuario_establecimientos e where e.usuario_id = u.usuario_id) from r_usuarios u where usuario_id = '<sub>'`.
  Si la versión es menor o no hay fila: DLQ de `inventario-organizacion` (§7) y `task replicas` (§2).
- Errores esperables de la API: 403 (arriba), 409 (`Idempotency-Key` en curso, módulo apagado, conteo: §5), 412 (`If-Match` viejo: volver a leer) y 422
  (por campo).

## 10. Recargar la migración del legado (solo local, R18)

Desde `../migracion-datos`: `task inventario -- --verificar`, después de `organizacion` y `catalogo`. Sin cambios en el legado responde
"Sin cambios". Si el legado cambió o ya hubo movimientos en la v2, esa empresa falla (R664): `task inventario:vaciar` lista lo que borraría
y `task inventario:vaciar -- --si` lo borra, **también lo registrado en la v2** para esas empresas.
