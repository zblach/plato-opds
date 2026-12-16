package main

import (
	"encoding/json"
	"fmt"
	"os"
	"time"
)

func main() {
	path := "/mnt/onboard/.adds/plato/bin/opds/go_launch_probe.log"
	log, err := os.Create(path)
	status := "Go probe reached main; sentinel write failed: "
	if err != nil {
		status += err.Error()
	} else {
		fmt.Fprintln(log, "Go probe reached main")
		for i, arg := range os.Args {
			fmt.Fprintf(log, "argv[%d]=%s\n", i, arg)
		}
		if err := log.Close(); err != nil {
			status += err.Error()
		} else {
			status = "Go probe reached main; sentinel written"
		}
	}

	for i := 0; i < 6; i++ {
		event, _ := json.Marshal(map[string]string{"type": "notify", "message": status})
		_, _ = fmt.Fprintln(os.Stdout, string(event))
		time.Sleep(time.Second)
	}
}
