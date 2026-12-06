package agentwire

// NodeSystemMajor is the Node.js major the system's NodeSource build
// provides; apt keeps it patched (ADR-0175).
const NodeSystemMajor = "22"

// NodeRuntimeMajors are the other Node.js majors an admin can install under
// /opt/jabali/node (ADR-0182). The agent installs only these and the panel
// offers only these, so the two can't drift.
var NodeRuntimeMajors = []string{"24", "26"}
