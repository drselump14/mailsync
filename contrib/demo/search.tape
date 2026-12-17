Set Shell "bash"
Set FontSize 15
Set Width 1400
Set Height 800
Set Padding 12
Set Theme "Catppuccin Mocha"
Set Framerate 12
Set TypingSpeed 60ms

Hide
Type "mailsync tui"
Enter
Sleep 4s
Show
Sleep 2s
# search every folder, results as you type
Type "\"
Sleep 1500ms
Type@150ms "friday"
Sleep 2s
Ctrl+U
Sleep 500ms
Type@120ms "from:marta"
Sleep 2s
Enter
Sleep 1s
# back in the reader, the results as its list
Enter
Sleep 2500ms
