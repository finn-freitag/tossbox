package grpcserver

import (
	"context"
	"errors"
	"io"

	agentv1 "github.com/finn-freitag/tb-proto/gen/agent/v1"
	"github.com/finn-freitag/tossbox/internal/core"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// authNode checks the client certificate exactly like Connect.
func (s *Server) authNode(ctx context.Context) (string, error) {
	nodeID, serial, err := peerNode(ctx)
	if err != nil {
		return "", status.Error(codes.Unauthenticated, err.Error())
	}
	if _, err := s.core.AuthenticateNode(ctx, nodeID, serial); err != nil {
		return "", status.Error(codes.PermissionDenied, "node certificate is not valid (any more); re-enroll the node")
	}
	return nodeID, nil
}

// Upload implements Artifacts.Upload: header, chunks (<= 1 MiB), trailer.
func (s *Server) Upload(stream grpc.ClientStreamingServer[agentv1.UploadRequest, agentv1.UploadResponse]) error {
	ctx := stream.Context()
	nodeID, err := s.authNode(ctx)
	if err != nil {
		return err
	}
	first, err := stream.Recv()
	if err != nil {
		return err
	}
	h := first.GetHeader()
	if h == nil {
		return status.Error(codes.InvalidArgument, "the first message must be the header")
	}
	up, err := s.core.BeginUpload(ctx, nodeID, h)
	if err != nil {
		return err
	}
	for {
		m, err := stream.Recv()
		if err != nil {
			if errors.Is(err, io.EOF) {
				err = status.Error(codes.InvalidArgument, "stream ended without trailer")
			}
			up.Abort(err)
			return err
		}
		switch msg := m.GetMsg().(type) {
		case *agentv1.UploadRequest_Chunk:
			if len(msg.Chunk) > core.ChunkSize {
				err := status.Errorf(codes.InvalidArgument, "chunk of %d bytes exceeds %d", len(msg.Chunk), core.ChunkSize)
				up.Abort(err)
				return err
			}
			if err := up.Write(msg.Chunk); err != nil {
				return err
			}
		case *agentv1.UploadRequest_Trailer:
			// Nothing may follow the trailer.
			if _, err := stream.Recv(); !errors.Is(err, io.EOF) {
				if err == nil {
					err = status.Error(codes.InvalidArgument, "message after the trailer")
				}
				up.Abort(err)
				return err
			}
			res, err := up.Finish(ctx, msg.Trailer)
			if err != nil {
				return err
			}
			return stream.SendAndClose(res)
		default:
			err := status.Error(codes.InvalidArgument, "unexpected message (second header?)")
			up.Abort(err)
			return err
		}
	}
}

// Download implements Artifacts.Download: header, then chunks from offset.
func (s *Server) Download(req *agentv1.DownloadRequest, stream grpc.ServerStreamingServer[agentv1.DownloadResponse]) error {
	ctx := stream.Context()
	nodeID, err := s.authNode(ctx)
	if err != nil {
		return err
	}
	hdr, rc, err := s.core.OpenDownload(ctx, nodeID, req)
	if err != nil {
		return err
	}
	defer rc.Close()
	if err := stream.Send(&agentv1.DownloadResponse{Msg: &agentv1.DownloadResponse_Header{Header: hdr}}); err != nil {
		return err
	}
	buf := make([]byte, core.ChunkSize)
	sent := hdr.GetOffset()
	for {
		n, err := io.ReadFull(rc, buf)
		if n > 0 {
			if err := stream.Send(&agentv1.DownloadResponse{Msg: &agentv1.DownloadResponse_Chunk{Chunk: buf[:n]}}); err != nil {
				return err
			}
			sent += int64(n)
		}
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			break
		}
		if err != nil {
			s.log.Warn("artifact download read", "artifact", req.GetArtifactId(), "err", err)
			return status.Error(codes.Unavailable, "reading the artifact failed")
		}
	}
	if sent != hdr.GetSizeBytes() {
		return status.Error(codes.Internal, "artifact payload is shorter than recorded")
	}
	return nil
}
