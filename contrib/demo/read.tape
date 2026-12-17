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
# the list view, a mail open beside it
Type "L"
Sleep 1500ms
Type@700ms "jj"
Sleep 800ms
Enter
Sleep 2s
# the next mails, then alone
Type@1500ms "JJ"
Sleep 800ms
Type "z"
Sleep 2s
Type "z"
Sleep 1s
Type "q"
Sleep 1s
# the keys, searchable
Type "?"
Sleep 1800ms
Type@180ms "unsub"
Sleep 2s
