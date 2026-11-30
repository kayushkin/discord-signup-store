module github.com/kayushkin/discord-signup-store

go 1.25.0

require (
	github.com/bwmarrin/discordgo v0.29.0
	github.com/kayushkin/llm-bridge v0.0.0
	github.com/mattn/go-sqlite3 v1.14.37
	github.com/yuin/goldmark v1.8.2
)

require (
	github.com/gorilla/websocket v1.5.4-0.20240701034025-d67f41855da4 // indirect
	golang.org/x/crypto v0.24.0 // indirect
	golang.org/x/net v0.26.0 // indirect
	golang.org/x/sys v0.21.0 // indirect
)

replace github.com/kayushkin/llm-bridge => ../llm-bridge
