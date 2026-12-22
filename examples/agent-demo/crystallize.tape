# Records the crystallization demo as docs/assets/crystallize-demo.gif: `task demo:gif`
# (needs VHS 2 — charm.land/vhs/v2 — with ttyd and ffmpeg, and Docker). The GIF is always generated from
# this tape and a real run of crystallize.sh, never edited by hand.
Output docs/assets/crystallize-demo.gif

Require docker
Require jq

Set Shell bash
Set FontSize 15
Set Width 1280
Set Height 960
Set Padding 20
Set WindowBar Colorful
Set Theme "Catppuccin Mocha"
Set TypingSpeed 35ms
Set PlaybackSpeed 2
Set WaitPattern /^\$ ?$/

Hide
Type "export PS1='$ ' FORCE_COLOR=1 COCON_DEMO_IMAGE=${COCON_DEMO_IMAGE:-ghcr.io/uemitcebi/cocon:demo} && clear"
Enter
Show

Sleep 500ms
Type "examples/agent-demo/crystallize.sh --yes"
Sleep 400ms
Enter
Wait+Screen@240s /Done in [0-9]+ s/
# crystallize.sh stops its stack before the prompt returns.
Wait@120s
Sleep 12s
