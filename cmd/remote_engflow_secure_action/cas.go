package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"

	repb "github.com/bazelbuild/remote-apis/build/bazel/remote/execution/v2"
	bspb "google.golang.org/genproto/googleapis/bytestream"
	"google.golang.org/protobuf/proto"
)

// Digest is a REAPI-style content digest (sha256 hex + byte size). The
// zero value is the empty-blob digest, but we always compute explicitly.
type Digest struct {
	Hash string
	Size int64
}

func (d Digest) String() string { return fmt.Sprintf("%s/%d", d.Hash, d.Size) }

func (d Digest) toProto() *repb.Digest { return &repb.Digest{Hash: d.Hash, SizeBytes: d.Size} }

// digestBytes computes the sha256 digest of in-memory bytes.
func digestBytes(b []byte) Digest {
	sum := sha256.Sum256(b)
	return Digest{Hash: hex.EncodeToString(sum[:]), Size: int64(len(b))}
}

// digestFile reads a file to compute its digest. The file is streamed, so
// large files don't blow the heap; we re-open in uploadFile for the upload.
func digestFile(path string) (Digest, error) {
	f, err := os.Open(path)
	if err != nil {
		return Digest{}, err
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		return Digest{}, err
	}
	return Digest{Hash: hex.EncodeToString(h.Sum(nil)), Size: n}, nil
}

// uploadBlob uploads a single in-memory blob to the CAS if the server reports
// it missing. Returns the Digest so callers can thread it into a Merkle node.
func (c *Client) uploadBlob(ctx context.Context, b []byte) (Digest, error) {
	d := digestBytes(b)
	missing, err := c.findMissing(ctx, []*repb.Digest{d.toProto()})
	if err != nil {
		return Digest{}, err
	}
	if len(missing) == 0 {
		return d, nil
	}
	if err := c.batchUpdate(ctx, []cASBatchEntry{{Digest: d, Data: b}}); err != nil {
		return Digest{}, err
	}
	return d, nil
}

// uploadFile uploads a file from disk; small files go through BatchUpdateBlobs,
// large files stream via ByteStream Write. The 4 MiB cutoff matches the
// REAPI-documented default max_batch_total_size_bytes.
const batchCutoff = 4 * 1024 * 1024

func (c *Client) uploadFile(ctx context.Context, path string) (Digest, error) {
	d, err := digestFile(path)
	if err != nil {
		return Digest{}, err
	}
	missing, err := c.findMissing(ctx, []*repb.Digest{d.toProto()})
	if err != nil {
		return Digest{}, err
	}
	if len(missing) == 0 {
		return d, nil
	}
	if d.Size <= batchCutoff {
		data, err := os.ReadFile(path)
		if err != nil {
			return Digest{}, err
		}
		if err := c.batchUpdate(ctx, []cASBatchEntry{{Digest: d, Data: data}}); err != nil {
			return Digest{}, err
		}
		return d, nil
	}
	f, err := os.Open(path)
	if err != nil {
		return Digest{}, err
	}
	defer f.Close()
	if err := c.byteStreamWrite(ctx, d, f); err != nil {
		return Digest{}, err
	}
	return d, nil
}

type cASBatchEntry struct {
	Digest Digest
	Data   []byte
}

// findMissing wraps FindMissingBlobs for a batch of digests.
func (c *Client) findMissing(ctx context.Context, digests []*repb.Digest) ([]*repb.Digest, error) {
	cas := repb.NewContentAddressableStorageClient(c.Conn)
	resp, err := cas.FindMissingBlobs(c.attach(ctx), &repb.FindMissingBlobsRequest{
		InstanceName: c.Instance,
		BlobDigests:  digests,
	})
	if err != nil {
		return nil, fmt.Errorf("FindMissingBlobs: %w", err)
	}
	return resp.MissingBlobDigests, nil
}

// batchUpdate uploads a set of blobs via BatchUpdateBlobs.
func (c *Client) batchUpdate(ctx context.Context, entries []cASBatchEntry) error {
	reqs := make([]*repb.BatchUpdateBlobsRequest_Request, 0, len(entries))
	for _, e := range entries {
		reqs = append(reqs, &repb.BatchUpdateBlobsRequest_Request{
			Digest: e.Digest.toProto(),
			Data:   e.Data,
		})
	}
	cas := repb.NewContentAddressableStorageClient(c.Conn)
	resp, err := cas.BatchUpdateBlobs(c.attach(ctx), &repb.BatchUpdateBlobsRequest{
		InstanceName: c.Instance,
		Requests:     reqs,
	})
	if err != nil {
		return fmt.Errorf("BatchUpdateBlobs: %w", err)
	}
	for _, r := range resp.Responses {
		if r.Status != nil && r.Status.Code != 0 {
			return fmt.Errorf("BatchUpdateBlobs: %s/%d failed: %s",
				r.Digest.Hash, r.Digest.SizeBytes, r.Status.Message)
		}
	}
	return nil
}

// byteStreamWrite streams one blob to the server. The resource name follows
// the REAPI convention: {instance}/uploads/{uuid}/blobs/{hash}/{size}.
func (c *Client) byteStreamWrite(ctx context.Context, d Digest, r io.Reader) error {
	bs := bspb.NewByteStreamClient(c.Conn)
	stream, err := bs.Write(c.attach(ctx))
	if err != nil {
		return fmt.Errorf("ByteStream.Write open: %w", err)
	}
	resource := formatUploadResource(c.Instance, d)
	buf := make([]byte, 1024*1024) // 1 MiB chunks
	var offset int64
	for {
		n, rerr := r.Read(buf)
		if n > 0 {
			req := &bspb.WriteRequest{
				ResourceName: resource,
				WriteOffset:  offset,
				Data:         buf[:n],
			}
			offset += int64(n)
			if offset == d.Size {
				req.FinishWrite = true
			}
			// Only the first message needs the resource name; keeping it on
			// every message is harmless and simpler.
			if err := stream.Send(req); err != nil {
				return fmt.Errorf("ByteStream.Write send: %w", err)
			}
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			return fmt.Errorf("read blob: %w", rerr)
		}
	}
	resp, err := stream.CloseAndRecv()
	if err != nil {
		return fmt.Errorf("ByteStream.Write close: %w", err)
	}
	if resp.CommittedSize != d.Size {
		return fmt.Errorf("ByteStream.Write short write: committed %d of %d", resp.CommittedSize, d.Size)
	}
	return nil
}

// byteStreamRead downloads a blob to w. Small enough blobs could use BatchReadBlobs
// but a single streaming path keeps the code simple.
func (c *Client) byteStreamRead(ctx context.Context, d Digest, w io.Writer) error {
	bs := bspb.NewByteStreamClient(c.Conn)
	stream, err := bs.Read(c.attach(ctx), &bspb.ReadRequest{
		ResourceName: formatReadResource(c.Instance, d),
	})
	if err != nil {
		return fmt.Errorf("ByteStream.Read open: %w", err)
	}
	var total int64
	for {
		msg, err := stream.Recv()
		if err == io.EOF {
			break
		}
		if err != nil {
			return fmt.Errorf("ByteStream.Read recv: %w", err)
		}
		n, werr := w.Write(msg.Data)
		if werr != nil {
			return werr
		}
		total += int64(n)
	}
	if total != d.Size {
		return fmt.Errorf("ByteStream.Read short read: got %d of %d bytes", total, d.Size)
	}
	return nil
}

// byteStreamReadResource reads a ByteStream resource name verbatim with no
// instance prefixing and no size verification. Used for growing resources
// like REAPI LogStream names (stdout_stream_name / stderr_stream_name) whose
// final length is unknown at open time; the server closes the stream once
// the writer finalizes.
func (c *Client) byteStreamReadResource(ctx context.Context, resourceName string, w io.Writer) error {
	bs := bspb.NewByteStreamClient(c.Conn)
	stream, err := bs.Read(c.attach(ctx), &bspb.ReadRequest{ResourceName: resourceName})
	if err != nil {
		return fmt.Errorf("ByteStream.Read open: %w", err)
	}
	for {
		msg, err := stream.Recv()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return fmt.Errorf("ByteStream.Read recv: %w", err)
		}
		if _, werr := w.Write(msg.Data); werr != nil {
			return werr
		}
	}
}

func formatUploadResource(instance string, d Digest) string {
	// A fresh UUID per upload is nice; a monotonic counter is fine too. Use a
	// simple derived identifier: the digest hash makes each upload stream
	// stable within a run, which plays well with server-side dedup.
	id := d.Hash
	if instance == "" {
		return fmt.Sprintf("uploads/%s/blobs/%s/%d", id, d.Hash, d.Size)
	}
	return fmt.Sprintf("%s/uploads/%s/blobs/%s/%d", instance, id, d.Hash, d.Size)
}

func formatReadResource(instance string, d Digest) string {
	if instance == "" {
		return fmt.Sprintf("blobs/%s/%d", d.Hash, d.Size)
	}
	return fmt.Sprintf("%s/blobs/%s/%d", instance, d.Hash, d.Size)
}

// uploadMessage marshals a proto message and uploads it as a blob.
func (c *Client) uploadMessage(ctx context.Context, m proto.Message) (Digest, error) {
	b, err := proto.Marshal(m)
	if err != nil {
		return Digest{}, err
	}
	return c.uploadBlob(ctx, b)
}
