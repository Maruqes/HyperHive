package api

import (
	"512SvMan/api/npmapi"
	"512SvMan/db"
	"512SvMan/env512"
	"512SvMan/extra"
	"512SvMan/nots"
	"512SvMan/npm"
	"512SvMan/services"
	ws "512SvMan/websocket"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	_ "net/http/pprof"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/Maruqes/512SvMan/logger"
	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
	"github.com/gorilla/websocket"
)

// This function will be set by main.go to allow access to newSlaveCount
var GetNewSlaveCountValue func() int = func() int { return 0 }

// Handler to serve newSlaveCount
func getNewSlaveCount(w http.ResponseWriter, r *http.Request) {
	count := GetNewSlaveCountValue()
	w.Header().Set("Content-Type", "application/json")
	fmt.Fprintf(w, `{"newSlaveCount": %d}`, count)
}

var upgrader = websocket.Upgrader{
	CheckOrigin: func(r *http.Request) bool {
		// allow all origins (customize for production)
		return true
	},
}

func wsHandler(w http.ResponseWriter, r *http.Request) {
	conn, err := upgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	defer conn.Close()
	ws.RegisterConnection(conn)

	// Keep the connection open
	for {
		if _, _, err := conn.NextReader(); err != nil {
			break
		}
	}
}

func applyCORSHeaders(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	h.Set("Access-Control-Allow-Origin", "*")
	h.Set("Access-Control-Allow-Methods", "*")
	h.Set("Access-Control-Allow-Headers", "*")
	h.Set("Access-Control-Max-Age", "600")
}

// statusRecorder captures the HTTP status code for logging.
type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (r *statusRecorder) Unwrap() http.ResponseWriter { return r.ResponseWriter }

func (r *statusRecorder) WriteHeader(code int) {
	r.status = code
	r.ResponseWriter.WriteHeader(code)
}

// latencyLogger measures and logs how long each request takes without touching handlers.
func latencyLogger(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Skip WebSocket upgrades to avoid wrapping hijacked writers.
		if isWebSocketRequest(r) {
			next.ServeHTTP(w, r)
			return
		}

		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		start := time.Now()
		next.ServeHTTP(rec, r)
		dur := time.Since(start)

		route := r.URL.Path
		if rc := chi.RouteContext(r.Context()); rc != nil {
			if len(rc.RoutePatterns) > 0 {
				// Join patterns to reveal placeholders like /virsh/{id}/start
				route = strings.Join(rc.RoutePatterns, "")
			}
		}

		logger.Infof("%s %s -> %d in %s", r.Method, route, rec.status, dur.Round(time.Millisecond))
	})
}

func isWebSocketRequest(r *http.Request) bool {
	connectionHeader := strings.ToLower(r.Header.Get("Connection"))
	upgradeHeader := strings.ToLower(r.Header.Get("Upgrade"))

	return strings.Contains(connectionHeader, "upgrade") && upgradeHeader == "websocket"
}

func websocketSafeTimeout(timeout time.Duration) func(http.Handler) http.Handler {
	base := middleware.Timeout(timeout)
	return func(next http.Handler) http.Handler {
		wrapped := base(next)
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if isWebSocketRequest(r) {
				next.ServeHTTP(w, r)
				return
			}
			wrapped.ServeHTTP(w, r)
		})
	}
}

var baseURL string

func protectedRoutes(w http.ResponseWriter, r *http.Request) {
	w.Write([]byte("This is a protected route"))
}

func SetCookieInBrowser(w http.ResponseWriter, token string, maxAge int) {
	http.SetCookie(w, &http.Cookie{
		Name:     "Authorization",
		Value:    token,
		MaxAge:   maxAge,
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
	})
}

func GetCookieFromRequest(r *http.Request) (string, error) {
	cookie, err := r.Cookie("Authorization")
	if err != nil {
		return "", err
	}
	return cookie.Value, nil
}

func register_nots(w http.ResponseWriter, r *http.Request) {
	token := r.URL.Query().Get("token")
	loginService := services.LoginService{}
	if !loginService.IsLoginValid(baseURL, token) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	// Only a valid token may replace the session cookie.
	SetCookieInBrowser(w, token, 3600)
	http.ServeFile(w, r, "static/nots.html")
}

// GET /notification/public-key → devolve a VAPID public key em JSON
func get_public_key(w http.ResponseWriter, r *http.Request) {
	pub := env512.VapidPublicKey
	if pub == "" {
		http.Error(w, "VAPID public key não configurada", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(map[string]string{
		"publicKey": pub,
	}); err != nil {
		http.Error(w, "failed to encode public key: "+err.Error(), http.StatusInternalServerError)
		return
	}
}

// POST /notification/subscribe → recebe subscription e guarda globalmente
func subscribe_nots(w http.ResponseWriter, r *http.Request) {
	var sub db.PushSubscription
	if err := json.NewDecoder(r.Body).Decode(&sub); err != nil {
		http.Error(w, "invalid body: "+err.Error(), http.StatusBadRequest)
		return
	}
	defer r.Body.Close()

	if err := db.DbSaveSubscription(r.Context(), sub); err != nil {
		http.Error(w, "failed to save subscription: "+err.Error(), http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	w.Write([]byte(`{"status":"ok"}`))
}

// DELETE /notification/subscriptions -> remove all stored push subscriptions
func delete_all_subscriptions(w http.ResponseWriter, r *http.Request) {
	if err := db.DbDeleteAllSubscriptions(r.Context()); err != nil {
		http.Error(w, "failed to delete subscriptions: "+err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Write([]byte(`{"status":"ok"}`))
}

// GET /notification/test sends a critical test notification to every channel.
func test_nots(w http.ResponseWriter, r *http.Request) {
	if err := nots.Notify(r.Context(), nots.Notification{
		Event:    "system.test",
		Severity: nots.SeverityCritical,
		Title:    "HyperHive",
		Body:     "This is a test notification.",
	}); err != nil {
		http.Error(w, "failed to send notifications: "+err.Error(), http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	w.Write([]byte(`{"status":"sent"}`))
}

// as the world caves in
func StartApi(exitAfterStart bool) {
	port, err := configuredAPIPort(os.Getenv("API_PORT"))
	if err != nil {
		panic(err)
	}
	hostAdmin := "127.0.0.1:81"
	baseURL = "http://" + hostAdmin
	initNoVNC()
	err = npm.SetupNPM(baseURL)

	if err != nil {
		panic(err)
	}

	if err := npm.InitializeUpstreams(context.Background()); err != nil {
		logger.Error("NPM upstream reconciliation: " + err.Error())
	}
	npmapi.SetBaseURL(baseURL)
	portNumber, _ := strconv.Atoi(port) // already validated by configuredAPIPort
	npmapi.SetAPIPort(portNumber)

	r := chi.NewRouter()

	r.Use(middleware.RequestID)
	r.Use(supportSafeRequestLog)
	r.Use(middleware.Logger)
	r.Use(middleware.Recoverer) // apanha panics
	r.Use(websocketSafeTimeout(time.Hour * 2))

	r.Use(stripAPIPrefix)

	r.Use(latencyLogger)

	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			applyCORSHeaders(w, r)
			if r.Method == http.MethodOptions {
				w.WriteHeader(http.StatusOK)
				return
			}
			next.ServeHTTP(w, r)
		})
	})

	r.Post("/login", loginHandler)
	setupMCPAPI(r, port)
	setupSupportAPI(r)
	setupSupportInternalAPI(r)

	//tem de estar fora a autenticacao esta dentro da rota
	//é das notifications hehe :D:D:D:D:D::D:D:D:D q funfaoummm
	r.Get("/nots/register", register_nots)
	r.Get("/static/notification-icon.png", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		http.ServeFile(w, r, "static/notification-icon.png")
	})
	r.Get("/icon.png", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		http.ServeFile(w, r, "static/a.png")
	})

	setupNoVNCAPI(r)
	setupGuestPublicAPI(r)

	//create a group protected by auth middleware
	r.Group(func(r chi.Router) {
		r.Use(authMiddleware)
		r.Use(broadcastNetworkChanged)

		r.Get("/new-slave-count", getNewSlaveCount)

		//NOTIFICATION heere HEHEHE
		firebaseSender := liveFirebaseSender{}
		r.Route("/notification", func(r chi.Router) {
			r.Post("/firebase/test", newFirebaseTestHandler(firebaseSender, false))
			r.Post("/firebase/check", newFirebaseTestHandler(firebaseSender, true))
			r.Get("/firebase/status", firebaseConfigurationStatus)
			r.Post("/firebase/devices", liveFirebaseDevices.register)
			r.Post("/firebase/devices/unregister", liveFirebaseDevices.unregister)
			r.Get("/rules", liveNotificationRules.listRules)
			r.Put("/rules/{category}", liveNotificationRules.putRule)
			r.Post("/send", liveNotificationSender.send)
			r.Get("/public-key", get_public_key)
			r.Post("/subscribe", subscribe_nots)
			r.Get("/test", test_nots) // opcional, para testes
			r.Delete("/subscriptions", delete_all_subscriptions)
		})
		r.Get("/sw.js", func(w http.ResponseWriter, r *http.Request) {
			http.ServeFile(w, r, "static/sw.js")
		})

		r.Get("/protected", protectedRoutes)

		r.Get("/ws", wsHandler)

		npmapi.SetupUpstreamAPI(r)
		npmapi.SetupProxyAPI(r)
		npmapi.Setup404API(r)
		npmapi.SetupStreamAPI(r)
		npmapi.SetupRedirectionAPI(r)
		npmapi.SetupCertAPI(r)
		npmapi.SetupAccessListAPI(r)

		setupVirshAPI(r)
		setupPCIAPI(r)
		setupNFSAPI(r)
		setupVMDiskAPI(r)
		setupProtocolAPI(r)
		setupLogsAPI(r)
		setupISOAPI(r)
		setupExtraAPI(r)
		setupInfoAPI(r)
		setupSmartDiskAPI(r)
		setupDiskHealthAPI(r)
		setupGoAccessAPI(r)
		setupStreamInfo(r)
		setupWireguardAPI(r)
		setupDNSMasqAPI(r)
		setupNetworkGraphAPI(r)
		setupBTRFS(r)
		setupNotsAPI(r)
		setupNotesAPI(r)
		setupK8sAPI(r)
		setupCelldAPI(r)
		setupSPAAPI(r)
		setupPowerScheduleAPI(r)
		setupEnergyAPI(r)
		setupAutomationsAPI(r)
	})

	configureAutomationSDK(r, port)

	go func() {
		// Expose pprof on localhost for live debugging of stuck goroutines.
		if err := http.ListenAndServe("127.0.0.1:6060", nil); err != nil {
			logger.Errorf("pprof server error: %v", err)
		}
	}()

	// Periodic heartbeat on websocket so clients can verify liveness.
	extra.StartHeartbeat(5 * time.Second)

	srv := &http.Server{
		Addr:              ":" + port,
		Handler:           r,
		ReadHeaderTimeout: 5 * time.Second,
		MaxHeaderBytes:    16 << 10,
		// ReadTimeout:       15 * time.Second,
		// WriteTimeout:      30 * time.Second,
		// IdleTimeout:       60 * time.Second,
	}

	if exitAfterStart {
		os.Exit(0)
	}

	logger.Info("MCP endpoint: http://<hyperhive-host>:" + port + "/mcp (MCP_TOKEN required)")
	if err := srv.ListenAndServe(); err != nil {
		logger.Errorf("api server error: %v", err)
	}
}
