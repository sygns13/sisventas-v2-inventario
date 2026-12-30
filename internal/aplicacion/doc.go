// Package aplicacion: casos de uso y puertos de Inventario. T3: retiros e
// ingresos libres (H-INV-04), ajustes por conteo (H-INV-05) y lotes (H-INV-07).
//
// Todo comando toma los bloqueos en el mismo orden (INV-NF3): existencias por
// producto y después lotes por producto e id. Con la existencia bloqueada,
// nadie más mueve el stock de ese producto en ese establecimiento.
package aplicacion
