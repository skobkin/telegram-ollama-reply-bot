// Package historyd serves the conversation history and image cache storage
// contract (internal/state) over ConnectRPC (docs/specs/volatile_history_service.md).
package historyd

// ProtocolVersion is the historyd.v1 wire contract version, sent in the
// x-historyd-protocol header. Versions are not compatible with each other:
// any change to the .proto files bumps it (TestProtocolDescriptorGolden).
const ProtocolVersion = 1
