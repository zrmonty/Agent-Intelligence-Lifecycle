package templates

import "embed"

// FS embeds the default AILC configuration, stage manifests, prompt templates,
// artifact templates, and ICM second-brain templates.
//
//go:embed config.yaml.tmpl stages/* artifacts/* icm/* icm/_reference/* icm/_working/*
var FS embed.FS
