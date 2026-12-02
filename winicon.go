package main

// The Windows icon resource (rsrc_windows_amd64.syso, committed) is generated
// from docs/assets/wolftv-icon.png by tools/winicon. Re-run after changing the
// icon; regular builds just link the committed .syso.

//go:generate go run ./tools/winicon -in docs/assets/wolftv-icon.png -out rsrc_windows_amd64.syso
