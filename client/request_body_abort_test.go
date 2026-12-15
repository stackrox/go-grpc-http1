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

import (
	"io"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type trackingReadCloser struct {
	data   []byte
	closed bool
}

func (r *trackingReadCloser) Read(p []byte) (int, error) {
	if len(r.data) == 0 {
		return 0, io.EOF
	}
	n := copy(p, r.data)
	r.data = r.data[n:]
	return n, nil
}

func (r *trackingReadCloser) Close() error {
	r.closed = true
	return nil
}

func TestResponseFullyReadReleasesRequestBody(t *testing.T) {
	reqBody := &trackingReadCloser{}
	inboundBody := &inboundRequestBody{body: reqBody}

	respBody := &responseBodyReleasingRequest{
		ReadCloser:     &trackingReadCloser{data: []byte("some data")},
		releaseReqBody: inboundBody.release,
	}

	_, err := io.ReadAll(respBody)
	require.NoError(t, err)

	assert.True(t, reqBody.closed, "request body should have been released after the response body was fully read")
}

func TestResponseCloseReleasesRequestBody(t *testing.T) {
	reqBody := &trackingReadCloser{}
	inboundBody := &inboundRequestBody{body: reqBody}

	respBody := &responseBodyReleasingRequest{
		ReadCloser:     &trackingReadCloser{data: []byte("unread data")},
		releaseReqBody: inboundBody.release,
	}

	require.NoError(t, respBody.Close())

	assert.True(t, reqBody.closed, "request body should have been released when the response body was closed")
}

func TestReleaseIsIdempotent(t *testing.T) {
	reqBody := &trackingReadCloser{}
	inboundBody := &inboundRequestBody{body: reqBody}

	inboundBody.release()
	inboundBody.release()

	assert.True(t, reqBody.closed)
}

type roundTripperFunc func(*http.Request) (*http.Response, error)

func (f roundTripperFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func TestOutboundRequestBodyAbortingTransport(t *testing.T) {
	reqBody := &trackingReadCloser{}

	transport := &outboundRequestBodyAbortingTransport{
		RoundTripper: roundTripperFunc(func(req *http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusOK,
				Body:       io.NopCloser(&trackingReadCloser{data: []byte("response")}),
				Header:     make(http.Header),
			}, nil
		}),
	}

	req := reqBodyAsInboundRequest(t, reqBody)
	resp, err := transport.RoundTrip(req)
	require.NoError(t, err)
	require.NotNil(t, resp.Body)
	assert.False(t, reqBody.closed, "request body must not be released before the response body has been read")

	_, err = io.ReadAll(resp.Body)
	require.NoError(t, err)

	assert.True(t, reqBody.closed, "request body should have been released after the response body was fully read")
}

func TestOutboundRequestBodyAbortingTransportNoInboundBody(t *testing.T) {
	transport := &outboundRequestBodyAbortingTransport{
		RoundTripper: roundTripperFunc(func(req *http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusOK,
				Body:       io.NopCloser(&trackingReadCloser{}),
				Header:     make(http.Header),
			}, nil
		}),
	}

	resp, err := transport.RoundTrip(reqBodyAsInboundRequest(t, nil))
	require.NoError(t, err)

	// The response body must be usable even if there is no inbound request body to release.
	_, err = io.ReadAll(resp.Body)
	require.NoError(t, err)
}

func reqBodyAsInboundRequest(t *testing.T, body io.ReadCloser) *http.Request {
	t.Helper()

	req, err := http.NewRequest(http.MethodPost, "http://test", http.NoBody)
	require.NoError(t, err)

	if body != nil {
		req.Body = body
		req = withInboundRequestBody(req)
	}
	return req
}
