package model

import (
	"crypto/rand"
	"encoding/hex"
	"strconv"
	"strings"
	"time"
)

type ID string

type Prefix string

const (
	PrefixOwner    Prefix = "own"
	PrefixClient   Prefix = "cli"
	PrefixMachine  Prefix = "mch"
	PrefixAgent    Prefix = "agt"
	PrefixMessage  Prefix = "msg"
	PrefixSession  Prefix = "ses"
	PrefixTask     Prefix = "tsk"
	PrefixInput    Prefix = "in"
	PrefixWorkflow Prefix = "wfl"
	PrefixProject  Prefix = "prj"
	PrefixChat     Prefix = "cht"
)

const idTimeWidth = 9

func NewID(p Prefix) ID { return NewIDAt(p, time.Now()) }

func NewIDAt(p Prefix, ts time.Time) ID {
	var b [8]byte
	_, _ = rand.Read(b[:])
	t := strconv.FormatInt(ts.UnixMilli(), 36)
	if n := idTimeWidth - len(t); n > 0 {
		t = strings.Repeat("0", n) + t
	}
	return ID(string(p) + "_" + t + hex.EncodeToString(b[:]))
}

func (id ID) Prefix() Prefix {
	p, _, ok := strings.Cut(string(id), "_")
	if !ok {
		return ""
	}
	return Prefix(p)
}
