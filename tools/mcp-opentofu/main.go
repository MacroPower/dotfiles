package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const version = "0.1.0"

func main() {
	err := run()
	if err != nil {
		fmt.Fprintf(os.Stderr, "%v\n", err)
		os.Exit(1)
	}
}

func run() error {
	userAgent := flag.String("user-agent", defaultUserAgent, "HTTP User-Agent header")
	proxyURL := flag.String("proxy-url", "", "HTTP proxy URL")
	logFile := flag.String("log-file", "", "path to JSON log file (append)")

	flag.Parse()

	logger, logCloser, err := openLogger(*logFile)
	if err != nil {
		return err
	}
	defer logCloser()

	transport := &http.Transport{}

	if *proxyURL != "" {
		u, err := url.Parse(*proxyURL)
		if err != nil {
			return fmt.Errorf("invalid proxy URL: %w", err)
		}

		transport.Proxy = http.ProxyURL(u)
	}

	httpClient := &http.Client{
		Transport: transport,
		Timeout:   defaultTimeout,
	}

	client := NewClient(
		WithHTTPClient(httpClient),
		WithUserAgent(*userAgent),
	)

	h := &handler{
		client: client,
		log:    logger,
	}

	srv := mcp.NewServer(
		&mcp.Implementation{Name: "mcp-opentofu", Version: version},
		nil,
	)

	mcp.AddTool(srv, &mcp.Tool{
		Name:        toolSearch,
		Description: "Search the OpenTofu Registry for providers, modules, resources, and data sources. Use bare terms (no 'terraform-provider-'/'terraform-module-' prefix).",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true},
	}, h.handleSearch)

	mcp.AddTool(srv, &mcp.Tool{
		Name: toolProviderDetails,
		Description: "Show an OpenTofu provider: its description, its versions, " +
			"and the name and a short description of each resource and data source of the latest version. " +
			"Use it to find the names that get_resource_docs and get_datasource_docs take. " +
			"Returns at most 5000 characters by default, and the end of a cut result gives the start_index of the next part.",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true},
	}, h.handleProviderDetails)

	mcp.AddTool(srv, &mcp.Tool{
		Name: toolModuleDetails,
		Description: "Show an OpenTofu module: its description, its versions, its popularity, and its forks. " +
			"The result does not hold the inputs, the outputs, or the usage of the module, " +
			"so read those in the repository of the module.",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true},
	}, h.handleModuleDetails)

	mcp.AddTool(srv, &mcp.Tool{
		Name: toolResourceDocs,
		Description: "Get the registry documentation of one provider resource, " +
			"for the latest provider version unless version names another one. " +
			"Use get_datasource_docs for a data source, and search_registry when you do not know the exact name. " +
			"Returns at most 5000 characters by default, and the end of a cut result gives the start_index of the next part.",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true},
	}, h.handleResourceDocs)

	mcp.AddTool(srv, &mcp.Tool{
		Name: toolDatasourceDocs,
		Description: "Get the registry documentation of one provider data source, " +
			"for the latest provider version unless version names another one. " +
			"Use get_resource_docs for a resource, and search_registry when you do not know the exact name. " +
			"Returns at most 5000 characters by default, and the end of a cut result gives the start_index of the next part.",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true},
	}, h.handleDatasourceDocs)

	addRegistryInfoResource(srv)

	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	defer cancel()

	err = srv.Run(ctx, &mcp.StdioTransport{})
	if err != nil {
		return fmt.Errorf("server: %w", err)
	}

	return nil
}

// openLogger creates a JSON [*slog.Logger] writing to the named file.
// Returns a discard logger and no-op closer when path is empty.
func openLogger(path string) (*slog.Logger, func(), error) {
	if path == "" {
		return slog.New(slog.DiscardHandler), func() {}, nil
	}

	err := os.MkdirAll(filepath.Dir(path), 0o755)
	if err != nil {
		return nil, nil, fmt.Errorf("creating log directory: %w", err)
	}

	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o644)
	if err != nil {
		return nil, nil, fmt.Errorf("opening %s: %w", path, err)
	}

	logger := slog.New(slog.NewJSONHandler(f, nil))

	return logger, func() {
		err := f.Close()
		if err != nil {
			fmt.Fprintf(os.Stderr, "closing log file: %v\n", err)
		}
	}, nil
}
