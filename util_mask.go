package main

import (
	"regexp"
)

// secretCmd: console commands whose argument is a password.
var secretCmd = regexp.MustCompile(`(?i)\b(password|rcon_password|rconpassword|g_password|sv_privatepassword|refereepassword|ref_password|login)\b(\s+)("[^"]*"|\S+)`)

// maskSecrets hides passwords in a console line before it is logged
// (`password "x"; connect ...`, `rcon_password x`). Pure (tested).
func maskSecrets(line string) string {
	return secretCmd.ReplaceAllString(line, `$1$2****`)
}
