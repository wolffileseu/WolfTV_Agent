package main

/* ------------------------------ pipe token --------------------------------
 *
 * WolfTV client 1.6+ protects its control pipe with a token: the agent hands
 * it to every ET it starts in the environment (WOLFTV_PIPE_TOKEN -- not on the
 * command line, which every local user can read) and sends it in its hello.
 * A connection without it gets nothing and cannot replace the agent's. Kept in
 * pipe-token (0600) next to config.json, so an agent restart or update still
 * talks to the ETs it adopts. Older clients ignore it.
 */

import (
	"crypto/rand"
	"encoding/hex"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

var pipeTok struct {
	once sync.Once
	val  string
}

func pipeTokenFile() string { return filepath.Join(agentDir(), "pipe-token") }

// pipeToken returns this installation's pipe token, creating it once.
// "" if it can be neither read nor written (the pipe then works without one).
func pipeToken() string {
	pipeTok.once.Do(func() {
		b, err := os.ReadFile(pipeTokenFile())
		if err == nil {
			if t := strings.TrimSpace(string(b)); validPipeToken(t) {
				pipeTok.val = t
				return
			}
		} else if !os.IsNotExist(err) {
			// there but unreadable (rights): never replace it -- the running
			// ETs expect that one; run without a token until it is fixed
			log.Printf("pipe token: cannot read %s: %v -- the ET pipes run without a token", pipeTokenFile(), err)
			return
		}
		buf := make([]byte, 24)
		if _, err := rand.Read(buf); err != nil {
			return
		}
		t := hex.EncodeToString(buf)
		if err := os.WriteFile(pipeTokenFile(), []byte(t+"\n"), 0o600); err != nil {
			log.Printf("pipe token: cannot write %s: %v -- the ET pipes run without a token", pipeTokenFile(), err)
			return
		}
		pipeTok.val = t
	})
	return pipeTok.val
}

// validPipeToken: 32..96 hex characters. Pure (tested).
func validPipeToken(t string) bool {
	if len(t) < 32 || len(t) > 96 {
		return false
	}
	for _, c := range t {
		if !strings.ContainsRune("0123456789abcdef", c) {
			return false
		}
	}
	return true
}

// pipeHello is the agent's hello on an ET pipe.
func pipeHello() pipeMsg { return pipeMsg{Cmd: "hello", Proto: 1, Token: pipeToken()} }
