package main

// The terminal owns a few keys and forwards everything else to the shell, so
// both halves of that split are pinned down here.
import "testing"

func TestHandleKeysKeepsPartialSequence(t *testing.T) {
	mt, st, _ := openPty()
	defer mt.Close()
	defer st.Close()
	mp, sp, _ := openPty()
	defer mp.Close()
	defer sp.Close()
	ft := &fterm{tty: st, pty: mp}
	if got := string(ft.handleKeys([]byte("\x1b[2"))); got != "\x1b[2" {
		t.Fatalf("partial escape sequence not kept: %q", got)
	}
}

func TestHandleKeysForwardsText(t *testing.T) {
	mt, st, _ := openPty()
	defer mt.Close()
	defer st.Close()
	mp, sp, _ := openPty()
	defer mp.Close()
	defer sp.Close()
	ft := &fterm{tty: st, pty: mp}
	ft.handleKeys([]byte("ls\r"))
	buf := make([]byte, 8)
	n, _ := sp.Read(buf)
	if string(buf[:n]) != "ls\r" && string(buf[:n]) != "ls\n" {
		t.Fatalf("typed bytes not forwarded to the shell: %q", buf[:n])
	}
}
