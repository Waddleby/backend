# GHCR can briefly report a manifest it has just accepted as missing. Source
# this file and run "retry COMMAND". Only wrap steps that are safe to repeat.
retry() {
  local attempt
  for attempt in 1 2 3 4; do
    if "$@"; then return 0; fi
    [[ $attempt == 4 ]] || sleep "$((attempt * ${RETRY_DELAY:-10}))"
  done
  return 1
}
