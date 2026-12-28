#!/usr/bin/env bash
# Modified by benjigill, 2026
set -e
[[ "${TRACE}" == "1" ]] && set -x

# write log message with timestamp
function log {
  local -r message="$1"
  local -r timestamp=$(date +"%Y-%m-%d %H:%M:%S")
  >&2 echo -e "${timestamp} ${message}"
}

# remove ANSI color codes from argument variable
function clean_colors {
  local -r input="$1"
  echo "${input}" | sed -E 's/\x1B\[[0-9;]*[mGK]//g'
}

# clean multiline text to be passed to Github API
function clean_multiline_text {
  local -r input="$1"
  local output
  output="${input//'%'/'%25'}"
  output="${output//$'\n'/'%0A'}"
  output="${output//$'\r'/'%0D'}"
  output="${output//$'<'/'%3C'}"
  echo "${output}"
}

# print the error blocks of a terragrunt log for the publish retry, one per line:
# colours removed, each block from a "│ Error: " line to its "╵" line, the text
# before the "│" dropped on every line, the lines joined with single spaces.
# A block that never reaches its "╵" prints UNCLOSED instead.
function read_error_blocks {
  local -r log_file="$1"
  clean_colors "$(cat "${log_file}")" | awk '
    BEGIN { bar = "│"; inblock = 0 }
    function flush(   s) {
      s = text
      gsub(/ +/, " ", s)
      sub(/^ /, "", s)
      sub(/ $/, "", s)
      print s
    }
    index($0, "│ Error: ") > 0 {
      if (inblock) print "UNCLOSED"
      inblock = 1
      text = ""
    }
    inblock {
      line = $0
      p = index(line, bar)
      if (p > 0) line = substr(line, p + length(bar))
      if (index($0, "╵") > 0) { flush(); inblock = 0; next }
      text = text " " line
    }
    END { if (inblock) print "UNCLOSED" }
  '
}

# whether one error block (see read_error_blocks) is the publish refusal, in one of
# the two forms the retry waits out: the aws_api_gateway_deployment resource, or a
# local-exec provisioner whose own output (after the last exit status) holds the refusal
function is_publish_refusal_block {
  local -r block="$1"
  local -r api_pattern='CreateDeployment, .*BadRequestException: No integration defined for method'
  local -r exit_pattern='^[0-9]+\. Output: '
  local -r script_message='calling the CreateDeployment operation: No integration defined for method'
  local tail

  if [[ "${block}" == "Error: creating API Gateway Deployment:"* ]]; then
    [[ "${block}" =~ ${api_pattern} ]]
    return
  fi
  if [[ "${block}" == "Error: local-exec provisioner error"* ]]; then
    # the failed script is echoed before the exit status, so only the text after the last one counts
    tail="${block##*"': exit status "}"
    [[ "${tail}" =~ ${exit_pattern} && "${tail}" == *"${script_message}"* ]]
    return
  fi
  return 1
}

# whether a terragrunt log holds at least one error block and only publish refusals
# arguments: log file
function is_publish_refusal {
  local -r log_file="$1"
  local block
  local count=0

  while IFS= read -r block; do
    if [[ "${block}" == "UNCLOSED" ]] || ! is_publish_refusal_block "${block}"; then
      return 1
    fi
    count=$((count + 1))
  done < <(read_error_blocks "${log_file}")

  [[ ${count} -gt 0 ]]
}

# run terragrunt command in the current directory
# arguments: terragrunt command
# output variables:
# terragrunt_log_file path to log file
# terragrunt_exit_code exit code of terragrunt command
function run_terragrunt {
  local -a command
  read -ra command <<< "$1"

  # terragrunt_log_file can be used later as file with execution output
  terragrunt_log_file=$(mktemp)

  terragrunt "${command[@]}" 2>&1 | tee "${terragrunt_log_file}"
  # terragrunt_exit_code can be used later to determine if execution was successful
  terragrunt_exit_code=${PIPESTATUS[0]}
}

# post comment to pull request
function comment {
  local -r message="$1"
  local comment_url="$2"

  if [[ -z "$comment_url" ]]; then
    # Try to get comments URL from GitHub event
    comment_url=$(jq -r '.pull_request.comments_url' "$GITHUB_EVENT_PATH")
    # may be getting called from something like branch deploy
    if [[ "${comment_url}" == "" || "${comment_url}" == "null" ]]; then
      comment_url=$(jq -r '.issue.comments_url' "$GITHUB_EVENT_PATH")
    fi
  fi
  if [[ "${comment_url}" == "" || "${comment_url}" == "null" ]]; then
    log "Skipping comment as there is not comment url"
    return
  fi
  local -r escaped_message=$(printf '%s' "$message" | sed 's/\\/\\\\/g; s/"/\\"/g; s/$/\\n/g; s/\t/\\t/g' | tr -d '\n')
  local -r tmpfile=$(mktemp)
  echo "{\"body\": \"$escaped_message\"}" > "$tmpfile"
  curl -s -S -H "Authorization: token $GITHUB_TOKEN" -H "Content-Type: application/json" -d @"$tmpfile" "$comment_url"
  rm "$tmpfile"
}

# Run INPUT_PRE_EXEC_* environment variables as Bash code
function setup_pre_exec {
  # Get all environment variables that match the pattern INPUT_PRE_EXEC_*
  local -r pre_exec_vars=$(env | grep -o '^INPUT_PRE_EXEC_[0-9]\+' | sort)
  # Loop through each pre-execution variable and execute its value (Bash code)
  local pre_exec_command
  while IFS= read -r pre_exec_var; do
    if [[ -n "${pre_exec_var}" ]]; then
      log "Evaluating ${pre_exec_var}"
      pre_exec_command="${!pre_exec_var}"
      eval "$pre_exec_command"
    fi
  done <<< "$pre_exec_vars"
}

# Run INPUT_POST_EXEC_* environment variables as Bash code
function setup_post_exec {
  # Get all environment variables that match the pattern INPUT_POST_EXEC_*
  local -r post_exec_vars=$(env | grep -o '^INPUT_POST_EXEC_[0-9]\+' | sort)
  # Loop through each pre-execution variable and execute its value (Bash code)
  local post_exec_command
  while IFS= read -r post_exec_var; do
    if [[ -n "${post_exec_var}" ]]; then
      log "Evaluating ${post_exec_var}"
      post_exec_command="${!post_exec_var}"
      eval "$post_exec_command"
    fi
  done <<< "$post_exec_vars"
}

# Check minimum supported version of Terragrunt
function check_minimum_supported_version {
  local -r min_version="0.77.22"
  local tg_version

  # Try to get terragrunt version, but fail open if we can't determine it
  if ! tg_version=$(terragrunt --version 2>/dev/null | grep -oE '[0-9]+\.[0-9]+\.[0-9]+'); then
    log "Warning: Could not determine Terragrunt version, continuing anyway"
    return 0
  fi

  # If we got an empty version string, fail open
  if [[ -z "${tg_version}" ]]; then
    log "Warning: Could not parse Terragrunt version, continuing anyway"
    return 0
  fi

  # Only check version if we successfully determined it
  if [[ "$(printf '%s\n' "$min_version" "$tg_version" | sort -V | head -n1)" != "$min_version" ]]; then
    log "Terragrunt version $tg_version is less than the minimum required version $min_version"
    exit 1
  fi

  log "Terragrunt version $tg_version meets minimum requirement $min_version"
}

# Check Terragrunt is installed
function check_terragrunt_installed {
  if ! command -v terragrunt &> /dev/null; then
    log "Terragrunt is not installed"
    exit 1
  fi
}

function main {
  log "Starting Terragrunt Action"
  trap 'log "Finished Terragrunt Action execution"' EXIT
  local -r tg_command=${INPUT_TG_COMMAND}
  local -r tg_comment=${INPUT_TG_COMMENT:-0}
  local -r tg_comment_url=${INPUT_TG_COMMENT_URL}  
  local -r tg_add_approve=${INPUT_TG_ADD_APPROVE:-1}
  local -r tg_output_capture=${INPUT_TG_OUTPUT_CAPTURE:-1}
  local -r tg_dir=${INPUT_TG_DIR:-${GITHUB_WORKSPACE}} # use GitHub workspace as default

  if [[ -z "${tg_command}" ]]; then
    log "tg_command is not set"
    exit 1
  fi

  check_terragrunt_installed
  check_minimum_supported_version

  setup_pre_exec

  # add auto approve for apply and destroy commands
  local tg_command_and_args="${tg_command}"

  if [[ "$tg_command" == "apply"* || "$tg_command" == "destroy"* ]]; then
    if [[ "${tg_add_approve}" == "1" ]]; then
      local approvePattern="^(apply|destroy)"
      # split command and arguments to insert -auto-approve
      if [[ $tg_command_and_args =~ $approvePattern ]]; then
          local matchedCommand="${BASH_REMATCH[0]}"
          local remainingArgs="${tg_command_and_args#$matchedCommand}"
          tg_command_and_args="${matchedCommand} -auto-approve ${remainingArgs}"
      fi
    fi
  fi

  # every attempt runs in the terragrunt directory, so change into it once
  cd "${tg_dir}"

  # a publish refused for a missing integration is retried, at most three times,
  # when the command is apply; runs counts the runs made so far
  local -r publish_retry_max=3
  local -r publish_retry_delay="${PUBLISH_RETRY_DELAY_SECONDS:-30}"
  local runs=1
  run_terragrunt "${tg_command_and_args}"
  while [[ "${terragrunt_exit_code}" != "0" && "${runs}" -le "${publish_retry_max}" && "${tg_command}" == apply* ]] && is_publish_refusal "${terragrunt_log_file}"; do
    local retry_message="Publish retry ${runs} of ${publish_retry_max}: API Gateway refused CreateDeployment, no integration defined for method; waiting ${publish_retry_delay}s, then running apply again"
    log "${retry_message}"
    echo "::warning title=Publish retry::${retry_message}"
    rm -f "${terragrunt_log_file}"
    sleep "${publish_retry_delay}"
    runs=$((runs + 1))
    run_terragrunt "${tg_command_and_args}"
  done
  setup_post_exec

  local -r log_file="${terragrunt_log_file}"
  trap 'rm -rf ${log_file}' EXIT

  local exit_code
  exit_code="${terragrunt_exit_code:-0}"

  local terragrunt_log_content
  terragrunt_log_content=$(cat "${log_file}")
  # output without colors
  local terragrunt_output
  terragrunt_output=$(clean_colors "${terragrunt_log_content}")

  if [[ "${tg_comment}" == "1" ]]; then
    comment "<details>
<summary>Execution result of \"$tg_command\" in \"${tg_dir}\"</summary>

\`\`\`terraform
${terragrunt_output}
\`\`\`

</details>
    " "$tg_comment_url"
  fi

  echo "tg_action_exit_code=${exit_code}" >> "${GITHUB_OUTPUT}"

  if [[ "${tg_output_capture}" == "1" ]]; then
    local tg_action_output
    tg_action_output=$(clean_multiline_text "${terragrunt_output}")
    echo "tg_action_output=${tg_action_output}" >> "${GITHUB_OUTPUT}"
  else
    log "Skipping tg_action_output capture (tg_output_capture=${tg_output_capture})"
  fi

  exit $exit_code
}

main "$@"
