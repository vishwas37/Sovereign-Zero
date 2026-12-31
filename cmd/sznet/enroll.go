package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strconv"

	"github.com/vishwas37/Sovereign-Zero/internal/cluster"
)

func enrollment(home string, args []string, pass []byte) error {
	if len(args) < 1 || len(args) > 2 {
		return errors.New(usage)
	}
	var id uint64
	switch args[0] {
	case "client":
	case "observer":
		id = cluster.Observer
	default:
		i, err := strconv.ParseUint(args[0], 10, 64)
		if err != nil || i < 1 || i > cluster.Count {
			return errors.New("choose client, observer or voter 1..4")
		}
		id = i
	}
	var host string
	if len(args) == 2 {
		host = args[1]
	}
	if err := cluster.Enroll(home, id, host, pass); err != nil {
		return err
	}
	fmt.Println("Created local role in", home, "— share only public.json")
	return nil
}

func assemble(dir string) error {
	c, err := cluster.Assemble(dir)
	if err != nil {
		return err
	}
	fmt.Fprintln(os.Stderr, "Roster fingerprint:", c.Fingerprint())
	return json.NewEncoder(os.Stdout).Encode(c)
}
