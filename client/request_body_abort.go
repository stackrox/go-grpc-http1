// Copyright (c) 2020 StackRox Inc.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License

package client

// The code in this file works around a Go 1.26 regression in httputil.ReverseProxy (see
// https://github.com/golang/go/issues/78973): the outbound request body is wrapped such that
// Close() calls no longer propagate to the underlying request body. As a consequence, when the
// upstream server ends a stream before the client has finished sending its request body (which
// happens for gRPC bidirectional streams as soon as the server sends a status), the goroutine
// copying the request body inside the HTTP transport blocks forever waiting for more data, and
// ReverseProxy never finishes serving the request -- in particular, the response trailers are
// never forwarded to the client.
//
// The workaround: remember the inbound request body, and close it as soon as the upstream
// response body has been fully read, which unblocks any pending request-body read. Closing the
// request body at that point is safe: with the response complete, the request body is no longer
// needed (this mirrors what the HTTP/2 transport itself does once the upstream stream has been
// reset, and what ReverseProxy does on Go versions where Close() propagates).
//
// The regression is fixed in Go 1.27
// (https://github.com/golang/go/commit/9a9246555f6cf7710141541200c31b83890019fb).
// TODO(ROX-40432): Remove this workaround once the minimum supported Go version is 1.27.

import (
	"context"
	"io"
	"net/http"
	"sync"
)

type inboundBodyContextKey struct{}

// inboundRequestBody holds the request body of the inbound request, allowing it to be released
// once the corresponding upstream response has been fully received.
type inboundRequestBody struct {
	body      io.ReadCloser
	closeOnce sync.Once
}

// release closes the underlying request body, unblocking any pending read of it. It is safe to
// call release multiple times.
func (b *inboundRequestBody) release() {
	b.closeOnce.Do(func() {
		_ = b.body.Close()
	})
}

// withInboundRequestBody registers the given request's body in the request context, such that it
// can be released by outboundRequestBodyAbortingTransport once the corresponding upstream
// response has been fully received.
func withInboundRequestBody(req *http.Request) *http.Request {
	if req.Body == nil {
		return req
	}
	reqBody := &inboundRequestBody{body: req.Body}
	return req.WithContext(context.WithValue(req.Context(), inboundBodyContextKey{}, reqBody))
}

// abortInboundBodyHandler wraps an http.Handler such that the request body of each request is
// registered in the request context, where it can be picked up by outboundRequestBodyAbortingTransport.
func abortInboundBodyHandler(handler http.Handler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		handler.ServeHTTP(w, withInboundRequestBody(r))
	}
}

// outboundRequestBodyAbortingTransport wraps an http.RoundTripper such that the inbound request
// body registered by abortInboundBodyHandler is released as soon as the response body has been
// fully read or closed.
type outboundRequestBodyAbortingTransport struct {
	http.RoundTripper
}

func (t *outboundRequestBodyAbortingTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := t.RoundTripper.RoundTrip(req)
	if err != nil || resp == nil || resp.Body == nil {
		return resp, err
	}

	reqBody, _ := req.Context().Value(inboundBodyContextKey{}).(*inboundRequestBody)
	if reqBody == nil {
		return resp, nil
	}

	resp.Body = &responseBodyReleasingRequest{ReadCloser: resp.Body, releaseReqBody: reqBody.release}
	return resp, nil
}

// responseBodyReleasingRequest wraps a response body such that the corresponding request body is
// released as soon as the response body is fully read (EOF or error) or closed.
type responseBodyReleasingRequest struct {
	io.ReadCloser
	releaseReqBody func()
}

func (b *responseBodyReleasingRequest) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if err != nil {
		// The response body is over (EOF or error), so the request body is no longer needed.
		b.releaseReqBody()
	}
	return n, err
}

func (b *responseBodyReleasingRequest) Close() error {
	// Release the request body first: with the Go 1.26 ReverseProxy regression, the underlying
	// response body Close() blocks until the request-body copy goroutine has finished, which is
	// exactly what releasing the request body unblocks.
	b.releaseReqBody()
	return b.ReadCloser.Close()
}
