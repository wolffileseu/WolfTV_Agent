package main

import (
	"regexp"
)

// secretCmd: console commands whose argument is a password.
var secretCmd = regexp.MustCompile(`(?i)\b(password|rcon_password|rconpassword|g_password|sv_privatepassword|refereepassword|ref_password|login|ref|rcon)\b(\s+)("[^"]*"|[^\s;]+)`)

// tvConnect: ETLTV `tv connect <master> <masterpw> <g_password>`.
var tvConnect = regexp.MustCompile(`(?i)\b(tv\s+connect\s+[^\s;]+)((?:\s+(?:"[^"]*"|[^\s;]+))+)`)

// maskSecrets hides passwords in a console line before it is logged
// (`password "x"; connect ...`, `rcon_password x`, `tv connect m pw pw`).
// `rcon <pw> <cmd>` keeps the command. Pure (tested).
func maskSecrets(line string) string {
	line = tvConnect.ReplaceAllString(line, `$1 ****`)
	return secretCmd.ReplaceAllString(line, `$1$2****`)
}
