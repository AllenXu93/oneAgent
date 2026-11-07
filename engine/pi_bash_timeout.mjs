// Pi supports mutating tool arguments before execution. Keep its native bash
// tool and process-group cancellation, adding a bound when the model omits it.
// The host's timeout is substituted when this file is written.
export default function (pi) {
  pi.on("tool_call", (event) => {
    if (event.toolName === "bash" && event.input.timeout === undefined) {
      event.input.timeout = __SECONDS__;
    }
  });
}
