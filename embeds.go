package main

import "embed"

//go:embed migrations/*.sql
var embeddedMigrations embed.FS

//go:embed all:web/dist
var embeddedWebDist embed.FS
