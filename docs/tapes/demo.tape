# cf-infra demo: bring an account back to its manifests
#
# Run with: mise run demo
# Requirements: Docker
#
# This tape runs cf-infra against a fake Cloudflare API (cf-infra-demo serve,
# filled by the intro scenario). Everything but the API is cf-infra's own
# code: plans, prompts, spinners and colors are real.

Output demo.gif
Output demo.mp4

# Dark theme (Tokyo Night inspired)
Set Theme { "name": "cf-infra-dark", "black": "#16161e", "red": "#f7768e", "green": "#9ece6a", "yellow": "#e0af68", "blue": "#7aa2f7", "magenta": "#bb9af7", "cyan": "#7dcfff", "white": "#a9b1d6", "brightBlack": "#565f89", "brightRed": "#f7768e", "brightGreen": "#9ece6a", "brightYellow": "#e0af68", "brightBlue": "#7aa2f7", "brightMagenta": "#bb9af7", "brightCyan": "#7dcfff", "brightWhite": "#c0caf5", "background": "#1a1b26", "foreground": "#a9b1d6", "selection": "#283457", "cursor": "#c0caf5" }

Set Shell "bash"
Set FontSize 20
Set Width 1400
Set Height 1000
Set Padding 20
Set WindowBar ""
Set TypingSpeed 50ms

# --- Hidden setup ---
Hide
Type "source /data/setup.sh"
Enter
Sleep 2s
Type "clear"
Enter
Sleep 500ms
Show

# --- Demo starts ---

# 1. A cloudflare-config style directory: one file per app, zones, Access
Sleep 700ms
Type "ls -R"
Sleep 350ms
Enter
Sleep 2.5s

# 2. Apply: read the account, show what drifted and what the manifests add,
#    confirm
Type "clear && cf-infra apply ."
Sleep 350ms
Enter
Sleep 9s

# 3. Confirm
Type "y"
Sleep 8s

# End
Sleep 2s
