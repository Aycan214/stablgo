# stablgo demo: find the locks, let it write the safe version, check again.
# Regenerate from the repository root (Windows, after .\build.ps1):
#   vhs docs/assets/demo.tape
Output docs/assets/demo.gif

Set Shell "powershell"
Set FontSize 15
Set Width 1000
Set Height 800
Set Padding 20
Set TypingSpeed 35ms
Set Theme { "name": "Larch", "background": "#0B0D0C", "foreground": "#ECEAE6", "cursor": "#DE8B4B" }

# A small project: one migration on main, a new one on the branch.
Hide
# Colors on even if the recording shell inherits NO_COLOR.
Type 'Remove-Item Env:NO_COLOR -ErrorAction SilentlyContinue; $env:Path = "$PWD;$env:Path"; & .\docs\assets\demo.ps1; Clear-Host'
Enter
Sleep 4s
Show

Type 'Get-Content db/migrations/0002_orders.sql'
Enter
Sleep 2500ms

Type 'stablgo db/migrations --base main'
Sleep 400ms
Enter
Wait+Screen@30s /are correct/
Sleep 5s

Type 'cls; stablgo fix db/migrations --base main --write'
Sleep 400ms
Enter
Wait+Screen@30s /before you commit it/
Sleep 5s

Type 'cls; stablgo db/migrations --base main --fail-on high'
Sleep 400ms
Enter
Wait+Screen@30s /are correct/
Sleep 4s

Hide
Type 'cd $env:TEMP; Remove-Item -Recurse -Force stablgo-demo'
Enter
Sleep 500ms
