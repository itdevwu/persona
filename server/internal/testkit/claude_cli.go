package testkit

// Answer the profile's sign-in check before a fake records a conversation start.
const ClaudeCLIAuthStatus = `case " $* " in
  *" auth status "*)
    printf '%s\n' "$*" >> "$CLI_FAKE_DIR/cli-auth-argv"
    echo '{"loggedIn":true}'
    exit 0 ;;
esac
`

// ClaudeCLIStart records a fake Claude invocation and reads any requested startup refusal.
const ClaudeCLIStart = ClaudeCLIAuthStatus + `printf '%s\n' "$*" >> "$CLI_FAKE_DIR/cli-argv"
printf '%s\n' "$CLAUDE_CONFIG_DIR" > "$CLI_FAKE_DIR/cli-profile"
for flag in session-id resume; do
  case " $* " in
    *" --$flag "*)
      if [ -f "$CLI_FAKE_DIR/refuse-$flag" ]; then
        cat "$CLI_FAKE_DIR/refuse-$flag" >&2
        exit 1
      fi ;;
  esac
done
`
