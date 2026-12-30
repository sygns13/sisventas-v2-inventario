package main

import (
	"testing"

	"github.com/sygns13/sisventas-v2-libs-go/config"
)

// Con solo lo obligatorio, los valores por defecto son válidos; el job lee sus
// variables con el prefijo SV.
func TestConfig(t *testing.T) {
	entorno := map[string]string{
		"SV_PG_DSN_APP": "a", "SV_PG_DSN_OWNER": "o", "SV_PG_DSN_RELAY": "r",
		"SV_NATS_URL": "nats://n", "SV_NATS_USER": "u", "SV_NATS_PASSWORD": "p",
	}
	buscar := func(k string) (string, bool) { v, ok := entorno[k]; return v, ok }
	cfg, err := config.LoadFrom[Config]("SV", buscar)
	if err != nil {
		t.Fatal(err)
	}
	if err := cfg.Particiones.Validar(); err != nil {
		t.Fatal(err)
	}
	entorno["SV_JOB_PARTICIONES_MESES"] = "13"
	if cfg, err = config.LoadFrom[Config]("SV", buscar); err != nil || cfg.Particiones.Validar() == nil {
		t.Fatalf("13 meses debe fallar: %+v, %v", cfg.Particiones, err)
	}
}
