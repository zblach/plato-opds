package main

import (
	"bufio"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/breml/rootcerts/embedded"
	"github.com/pelletier/go-toml/v2"
)

var output = json.NewEncoder(os.Stdout)

type event struct {
	Type    string `json:"type"`
	Message string `json:"message,omitempty"`
}

func trace() {
	const path = "/mnt/onboard/.adds/plato/bin/opds/go_dependency_probe.log"
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0644)
	if err != nil {
		return
	}
	_, _ = fmt.Fprintf(f, "[%s] main entered\n", time.Now().Format("15:04:05"))
	_ = f.Close()
}

func main() {
	trace()
	for i := 0; i < 6; i++ {
		_ = output.Encode(event{Type: "notify", Message: "Go dependency probe reached main"})
		time.Sleep(time.Second)
	}
}

// Keep the same package imports as the fetcher so their initialization is
// included in this runtime/startup bisection, without running sync logic.
var _ = []interface{}{
	bufio.NewReader,
	context.Background,
	encodingXMLMarker,
	errors.Is,
	io.ReadAll,
	http.DefaultClient,
	url.URL{},
	os.Args,
	signal.Notify,
	filepath.Join,
	sort.Strings,
	strconv.ParseBool,
	strings.Cut,
	syscall.SIGTERM,
	toml.Unmarshal,
	tls.Config{},
	x509.NewCertPool,
	embedded.MozillaCACertificatesPEM,
}

var encodingXMLMarker = xml.Name{}
