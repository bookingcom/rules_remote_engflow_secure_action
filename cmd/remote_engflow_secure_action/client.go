package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"net/url"
	"os"
	"strings"
	"sync"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
)

const (
	defaultConcurrency         = 32
	defaultBatchThresholdBytes = 65536
	defaultBatchMaxBytes       = 4 * 1024 * 1024
	defaultBatchMaxCount       = 256
)

// perfOpts holds CAS I/O performance tuning settings for a Client.
type perfOpts struct {
	Concurrency         int
	BatchThresholdBytes int64
	BatchMaxBytes       int64
	BatchMaxCount       int
}

// Client bundles a gRPC connection to the remote execution server plus the
// per-request metadata (auth, extra headers, instance) that every REAPI call
// needs attached.
type Client struct {
	Conn     *grpc.ClientConn
	Instance string
	// baseMD is the request metadata attached to every outgoing RPC.
	baseMD metadata.MD
	perf   perfOpts

	capsOnce           sync.Once
	cachedMaxBatchSize int64
}

func (c *Client) concurrency() int {
	if c.perf.Concurrency > 0 {
		return c.perf.Concurrency
	}
	return defaultConcurrency
}

func (c *Client) batchThresholdBytes() int64 {
	if c.perf.BatchThresholdBytes > 0 {
		return c.perf.BatchThresholdBytes
	}
	return defaultBatchThresholdBytes
}

func (c *Client) batchMaxCount() int {
	if c.perf.BatchMaxCount > 0 {
		return c.perf.BatchMaxCount
	}
	return defaultBatchMaxCount
}

// dial opens the gRPC channel described by clientFlags.
func dial(ctx context.Context, cf *clientFlags) (*Client, error) {
	target, useTLS, err := parseServer(cf.Server)
	if err != nil {
		return nil, fmt.Errorf("--server: %w", err)
	}
	if cf.Insecure {
		useTLS = false
	}

	var creds credentials.TransportCredentials
	if useTLS {
		tlsCfg := &tls.Config{MinVersion: tls.VersionTLS12}
		if cf.TLSCA != "" {
			pem, err := os.ReadFile(cf.TLSCA)
			if err != nil {
				return nil, fmt.Errorf("--tls-ca: %w", err)
			}
			pool := x509.NewCertPool()
			if !pool.AppendCertsFromPEM(pem) {
				return nil, fmt.Errorf("--tls-ca: no certificates parsed from %s", cf.TLSCA)
			}
			tlsCfg.RootCAs = pool
		}
		creds = credentials.NewTLS(tlsCfg)
	} else {
		creds = insecure.NewCredentials()
	}

	// 64 MiB receive cap covers REAPI directory + BatchUpdate responses; the
	// server-advertised max message size trumps this for the hot CAS path,
	// which uses ByteStream anyway.
	conn, err := grpc.NewClient(
		target,
		grpc.WithTransportCredentials(creds),
		grpc.WithDefaultCallOptions(
			grpc.MaxCallRecvMsgSize(64*1024*1024),
			grpc.MaxCallSendMsgSize(64*1024*1024),
		),
	)
	if err != nil {
		return nil, fmt.Errorf("gRPC dial %s: %w", target, err)
	}

	md := metadata.New(nil)
	if cf.AuthToken != "" {
		md.Set("x-engflow-auth-method", cf.AuthMethod)
		md.Set("x-engflow-auth-token", cf.AuthToken)
	}
	for _, h := range cf.helperHeaders {
		md.Append(h[0], h[1])
	}
	extra, err := cf.extraHeaders()
	if err != nil {
		conn.Close()
		return nil, err
	}
	for _, h := range extra {
		md.Append(h[0], h[1])
	}
	return &Client{
		Conn:     conn,
		Instance: cf.Instance,
		baseMD:   md,
		perf: perfOpts{
			Concurrency:         cf.Concurrency,
			BatchThresholdBytes: cf.BatchThresholdBytes,
			BatchMaxBytes:       cf.BatchMaxBytes,
			BatchMaxCount:       cf.BatchMaxCount,
		},
	}, nil
}

func (c *Client) Close() error { return c.Conn.Close() }

// attach returns ctx with the Client's base metadata merged in. Nothing
// server-side routes on instance via metadata (it's an RPC field), so we only
// carry auth / extra headers here.
func (c *Client) attach(ctx context.Context) context.Context {
	if len(c.baseMD) == 0 {
		return ctx
	}
	return metadata.NewOutgoingContext(ctx, c.baseMD.Copy())
}

// parseServer accepts either a bare host:port or a URL with scheme grpc://
// (plaintext) / grpcs:// (TLS). Returns the dial target and a TLS hint.
func parseServer(spec string) (target string, useTLS bool, err error) {
	switch {
	case strings.HasPrefix(spec, "grpcs://"):
		return strings.TrimPrefix(spec, "grpcs://"), true, nil
	case strings.HasPrefix(spec, "grpc://"):
		return strings.TrimPrefix(spec, "grpc://"), false, nil
	case strings.Contains(spec, "://"):
		u, err := url.Parse(spec)
		if err != nil {
			return "", false, err
		}
		return "", false, fmt.Errorf("unsupported scheme %q (use grpc:// or grpcs://)", u.Scheme)
	default:
		// Bare host:port — default to TLS, which matches EngFlow's hosted
		// endpoint. Callers who need plaintext pass --insecure.
		return spec, true, nil
	}
}

// readFileTrimmed reads a file and strips trailing whitespace (newline-friendly
// for tokens exported with `echo token > file`).
func readFileTrimmed(path string) (string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	return strings.TrimRight(string(b), " \t\r\n"), nil
}
