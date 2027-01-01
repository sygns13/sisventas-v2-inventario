# sisventas-v2 · inventario

Existencias, lotes, reservas, kardex y transferencias de la v2 de Sistema de Ventas (Go).

```
task up:inventario                # en ../plataforma: stack, organizacion, catalogo e inventario
task test                         # unitarias
task test:integracion             # PostgreSQL y NATS en Testcontainers
task replicas -- -tenant <uuid>   # carga las réplicas de una empresa
task e2e                          # contra el stack
```

API: `https://app.sisventas.localhost/api/inventario` (contrato en `contratos/openapi/inventario.v1.yaml`).
Operación: [RUNBOOK.md](RUNBOOK.md). Guía de desarrollo: [CLAUDE.md](CLAUDE.md). CI: la e2e con el compose completo corre solo en
`master` (o a mano con *Run workflow*).
