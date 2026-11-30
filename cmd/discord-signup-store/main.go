package main

import (
	"context"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	discordsignup "github.com/kayushkin/discord-signup-store"
	"github.com/kayushkin/llm-bridge/servicesettings"
)

func main() {
	// Every variable this process reads is declared in settings.go. A value
	// that does not parse, or a set DISCORD_ variable nobody declared, stops
	// the start here and names itself.
	settings, err := discordsignup.NewSettingsRegistry(servicesettings.ProcessEnvironment())
	if err != nil {
		log.Fatal(err)
	}

	// Loopback by default, deliberately. The admin routes on this server edit
	// rosters and have no auth of their own; nginx publishes only /interactions.
	// A wildcard bind here would put the whole API on the network.
	addr := settings.String(discordsignup.SettingListenAddress)
	dataDir := settings.String(discordsignup.SettingDataDirectory)

	// No fallback and no default. Without the right public key every request
	// from Discord fails verification, the endpoint will not even save in the
	// Developer Portal, and a service that started anyway would look healthy
	// while answering 401 to everything.
	if err := settings.CheckRequired(); err != nil {
		log.Fatal(err)
	}
	verifier, err := discordsignup.NewInteractionVerifier(settings.String(discordsignup.SettingApplicationPublicKey))
	if err != nil {
		log.Fatalf("discord public key: %v", err)
	}

	store, err := discordsignup.Open(dataDir)
	if err != nil {
		log.Fatalf("open store: %v", err)
	}
	defer store.Close()

	// The bot token is resolved from auth-store on first use, not read here, so
	// a token rotation is picked up by a 401 retry rather than a restart.
	discord := discordsignup.NewDiscordClient(
		settings.String(discordsignup.SettingDiscordAPIBase),
		discordsignup.AuthStoreTokenResolver(
			settings.String(discordsignup.SettingAuthStoreURL),
			settings.String(discordsignup.SettingAuthStoreToken),
			settings.String(discordsignup.SettingBotTokenCredentialProvider),
			settings.String(discordsignup.SettingBotTokenCredentialAccount),
		),
	)

	srvAPI := discordsignup.NewServer(store, verifier, discord)
	// Once file-store and message-store live in llm-bridge-server, the bridge
	// settings send both there; unset, the standalone stores are called.
	llmBridge, err := discordsignup.LLMBridgeFromSettings(settings)
	if err != nil {
		log.Fatalf("llm-bridge settings: %v", err)
	}
	if llmBridge != nil {
		srvAPI.EnableMessageStore(discordsignup.NewLLMBridgeMessageStoreClient(llmBridge))
		log.Printf("DM channels are filed with llm-bridge-server's message-store at %s, for %s", llmBridge.BaseURL, llmBridge.RecordOwnerPrincipalID)
	} else if messages := discordsignup.NewMessageStoreClient(settings.String(discordsignup.SettingMessageStoreURL)); messages != nil {
		srvAPI.EnableMessageStore(messages)
	} else {
		log.Print("DM channels are not filed with message-store (MESSAGE_STORE_URL unset)")
	}

	// The zone a time typed into a Discord form is read in. One per deployment
	// because a modal holds five fields and a timezone picker is not worth one
	// of them; the form's own label prints it so nobody has to guess.
	if zone := settings.String(discordsignup.SettingDefaultTimezone); zone != "" {
		if _, err := time.LoadLocation(zone); err != nil {
			log.Fatalf("DISCORD_DEFAULT_TIMEZONE=%q is not an IANA zone name: %v", zone, err)
		}
		srvAPI.SetDefaultTimezone(zone)
		filled, err := srvAPI.FillTimezoneOnImportedEvents()
		if err != nil {
			log.Fatalf("fill timezone on imported events: %v", err)
		}
		if filled > 0 {
			log.Printf("gave %d imported events the default timezone %s", filled, zone)
		}
	} else {
		log.Print("DISCORD_DEFAULT_TIMEZONE is not set — times typed into Discord forms will " +
			"be read as UTC, which is almost certainly not what anyone means")
	}

	// The browser surface is optional. Without a redirect URL the login routes
	// answer 501 and everything else — buttons, rosters, the API — still works.
	if redirect := settings.String(discordsignup.SettingOAuthRedirectURL); redirect != "" {
		srvAPI.EnableWeb(&discordsignup.OAuthConfig{
			// The application id doubles as the OAuth client id.
			ClientID:    settings.String(discordsignup.SettingApplicationID),
			RedirectURL: redirect,
			// A DIFFERENT auth-store credential from the bot token. Two
			// secrets with different blast radii should not share a row: the
			// client secret can mint user logins, the bot token can act in
			// every server.
			ResolveClientSecret: discordsignup.AuthStoreTokenResolver(
				settings.String(discordsignup.SettingAuthStoreURL),
				settings.String(discordsignup.SettingAuthStoreToken),
				settings.String(discordsignup.SettingBotTokenCredentialProvider),
				settings.String(discordsignup.SettingOAuthClientSecretCredentialAccount),
			),
		})
		log.Printf("web surface enabled, callback %s", redirect)
		// Avatars keep the photos people upload in file-store until the
		// drawing is approved. Without file-store the avatar page says so.
		if llmBridge != nil {
			srvAPI.EnableAvatars(discordsignup.NewLLMBridgeFileStoreClient(llmBridge))
			log.Printf("avatar photos are kept in llm-bridge-server's file-store at %s", llmBridge.BaseURL)
		} else if files := discordsignup.NewFileStoreClient(
			settings.String(discordsignup.SettingFileStoreURL),
			settings.String(discordsignup.SettingFileStoreServiceToken),
		); files != nil {
			srvAPI.EnableAvatars(files)
		} else {
			log.Print("avatar uploads disabled (FILE_STORE_URL or FILE_STORE_SERVICE_TOKEN unset)")
		}
	} else {
		log.Print("web surface disabled (DISCORD_OAUTH_REDIRECT_URL unset)")
	}

	// The gateway is what makes Discord's own Interested button feed the
	// roster: GUILD_SCHEDULED_EVENT_USER_ADD is delivered over the socket and
	// nowhere else. Supervised in the background and reopened whenever it
	// closes, because everything else here — buttons, rosters, the web page,
	// the interaction endpoint — works without it, and refusing to boot over a
	// socket would take all of that down with it. /healthz carries its state.
	if settings.Boolean(discordsignup.SettingPresenceRecordingEnabled) {
		srvAPI.EnablePresenceRecording()
		log.Print("presence recording is on: the gateway asks for GUILD_PRESENCES and every change of status is kept")
	}
	if !settings.Boolean(discordsignup.SettingGatewayDisabled) {
		gatewaySupervisor := discordsignup.NewGatewaySupervisor(srvAPI, discordsignup.AuthStoreTokenResolver(
			settings.String(discordsignup.SettingAuthStoreURL),
			settings.String(discordsignup.SettingAuthStoreToken),
			settings.String(discordsignup.SettingBotTokenCredentialProvider),
			settings.String(discordsignup.SettingBotTokenCredentialAccount),
		))
		srvAPI.ReportGatewayStatus(gatewaySupervisor.Status)
		// Never stopped: the process exits by signal and Discord times the
		// socket out, as it did before this supervisor existed.
		go gatewaySupervisor.Run(make(chan struct{}))
	} else {
		log.Print("gateway disabled — Discord's Interested button will NOT feed the roster")
	}

	// Events whose time has passed, moved to the archive and their signup cards
	// stripped of buttons. Every five minutes: often enough that a card stops
	// taking signups shortly after the event ends, cheap enough to ignore.
	go func() {
		for range time.Tick(5 * time.Minute) {
			if _, err := srvAPI.CompleteFinishedEvents(); err != nil {
				log.Printf("complete finished events: %v", err)
			}
		}
	}()

	// Expired logins and abandoned login attempts, cleared hourly. Without this
	// oauth_states grows by one row for every login someone starts and never
	// finishes.
	go func() {
		for range time.Tick(time.Hour) {
			if err := store.SweepExpiredSessions(); err != nil {
				log.Printf("sweep sessions: %v", err)
			}
		}
	}()

	mux := http.NewServeMux()
	srvAPI.RegisterHandlers(mux)
	discordsignup.RegisterSettingsHandler(mux, settings)

	srv := &http.Server{
		Addr:              addr,
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
	}

	go func() {
		log.Printf("discord-signup-store listening on %s (data=%s)", addr, store.DataDir())
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Fatalf("listen: %v", err)
		}
	}()

	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGINT, syscall.SIGTERM)
	<-stop
	log.Println("shutting down…")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = srv.Shutdown(ctx)
}
