package main

import (
	"embed"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"
	"golang.org/x/crypto/ssh"
)

//go:embed frontend
var frontend embed.FS

var upgrader = websocket.Upgrader{
	CheckOrigin: func(r *http.Request) bool {
		return true
	},
}

type ServerManager struct {
	servers     map[string]Server
	projects    map[string]Project
	connections map[string]*ssh.Client
	sessions    map[string]*ssh.Session
	stdinPipes  map[string]io.WriteCloser
	wsConns     map[string]*websocket.Conn
	wsMutexes   map[string]*sync.Mutex
	mu          sync.RWMutex
}

type Server struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	Host       string `json:"host"`
	Port       int    `json:"port"`
	Username   string `json:"username"`
	AuthType   string `json:"authType"`
	Password   string `json:"password"`
	PrivateKey string `json:"privateKey"`
}

type Project struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	ServerID    string `json:"serverId"`
	Script      string `json:"script"`
	Description string `json:"description"`
}

var manager = NewServerManager()

const dataFile = "data.json"
const configFile = "config.json"
const defaultPort = 10013

type Config struct {
	Port        int  `json:"port"`
	OpenBrowser bool `json:"openBrowser"`
}

func loadConfig() *Config {
	config := &Config{
		Port:        defaultPort,
		OpenBrowser: true,
	}

	data, err := os.ReadFile(configFile)
	if err != nil {
		if !os.IsNotExist(err) {
			log.Printf("读取配置文件失败: %v", err)
		}
		return config
	}

	if err := json.Unmarshal(data, config); err != nil {
		log.Printf("解析配置文件失败: %v", err)
		return config
	}

	if config.Port == 0 {
		config.Port = defaultPort
	}

	return config
}

func saveConfig(config *Config) {
	data, err := json.MarshalIndent(config, "", "  ")
	if err != nil {
		log.Printf("序列化配置失败: %v", err)
		return
	}

	if err := os.WriteFile(configFile, data, 0644); err != nil {
		log.Printf("保存配置文件失败: %v", err)
	}
}

func main() {
	flagPort := flag.Int("port", 0, "服务端口")
	flagPortShort := flag.Int("p", 0, "服务端口（短格式）")
	flagOpenBrowser := flag.Bool("open-browser", false, "启动后自动打开浏览器")
	flagOpenBrowserShort := flag.Bool("o", false, "启动后自动打开浏览器（短格式）")
	flag.Parse()

	config := loadConfig()

	port := defaultPort
	if *flagPortShort > 0 {
		port = *flagPortShort
	} else if *flagPort > 0 {
		port = *flagPort
	} else if config.Port > 0 {
		port = config.Port
	}

	openBrowser := true
	if *flagOpenBrowserShort {
		openBrowser = true
	} else if *flagOpenBrowser {
		openBrowser = true
	} else {
		openBrowser = config.OpenBrowser
	}

	loadData()

	http.HandleFunc("/", serveIndex)
	http.HandleFunc("/ws", handleWebSocket)
	http.HandleFunc("/api/servers", handleServers)
	http.HandleFunc("/api/projects", handleProjects)
	http.HandleFunc("/api/project/", handleProjectData)

	fmt.Println("")
	fmt.Println("  ╔═══════════════════════════════════════════════════════════╗")
	fmt.Println("  ║                                                           ║")
	fmt.Println("  ║   🚀 OKSSH - 一键SSH脚本执行器                           ║")
	fmt.Println("  ║                                                           ║")
	fmt.Println("  ╚═══════════════════════════════════════════════════════════╝")
	fmt.Println("")
	fmt.Println("  ✅ 服务已启动")
	fmt.Printf("  📍 访问地址: http://127.0.0.1:%d\n", port)
	if openBrowser {
		fmt.Println("  🌐 正在打开浏览器...")
	}
	fmt.Println("")
	fmt.Println("  按 Ctrl+C 停止服务器")
	fmt.Println("")

	if openBrowser {
		go openBrowserAuto(fmt.Sprintf("http://127.0.0.1:%d", port))
	}

	log.Fatal(http.ListenAndServe(fmt.Sprintf("127.0.0.1:%d", port), nil))
}

func openBrowserAuto(url string) {
	time.Sleep(500 * time.Millisecond)
	var err error
	switch runtime.GOOS {
	case "windows":
		err = exec.Command("cmd", "/c", "start", url).Start()
	case "darwin":
		err = exec.Command("open", url).Start()
	case "linux":
		browsers := []string{"xdg-open", "google-chrome", "firefox", "chromium"}
		for _, browser := range browsers {
			cmd := exec.Command(browser, url)
			if err = cmd.Start(); err == nil {
				break
			}
		}
	default:
		log.Printf("不支持自动打开浏览器: %s", runtime.GOOS)
		return
	}
	if err != nil {
		log.Printf("打开浏览器失败: %v", err)
	}
}

func NewServerManager() *ServerManager {
	return &ServerManager{
		servers:     make(map[string]Server),
		projects:    make(map[string]Project),
		connections: make(map[string]*ssh.Client),
		sessions:    make(map[string]*ssh.Session),
		stdinPipes:  make(map[string]io.WriteCloser),
		wsConns:     make(map[string]*websocket.Conn),
		wsMutexes:   make(map[string]*sync.Mutex),
	}
}

func loadData() {
	data, err := os.ReadFile(dataFile)
	if err != nil {
		return
	}

	type Data struct {
		Servers  []Server  `json:"servers"`
		Projects []Project `json:"projects"`
	}

	var dataStruct Data
	if err := json.Unmarshal(data, &dataStruct); err == nil {
		for _, s := range dataStruct.Servers {
			manager.servers[s.ID] = s
		}
		for _, p := range dataStruct.Projects {
			manager.projects[p.ID] = p
		}
	}
}

func saveData() {
	servers := make([]Server, 0, len(manager.servers))
	for _, s := range manager.servers {
		servers = append(servers, s)
	}

	projects := make([]Project, 0, len(manager.projects))
	for _, p := range manager.projects {
		projects = append(projects, p)
	}

	data := map[string]interface{}{
		"servers":  servers,
		"projects": projects,
	}

	jsonData, _ := json.MarshalIndent(data, "", "  ")
	os.WriteFile(dataFile, jsonData, 0644)
}

func serveIndex(w http.ResponseWriter, r *http.Request) {
	path := r.URL.Path

	if path == "/" {
		path = "/index.html"
	}

	filePath := "frontend" + path

	data, err := frontend.ReadFile(filePath)
	if err != nil {
		http.Error(w, "File not found", 404)
		return
	}

	switch {
	case strings.HasSuffix(path, ".js"):
		w.Header().Set("Content-Type", "application/javascript")
	case strings.HasSuffix(path, ".css"):
		w.Header().Set("Content-Type", "text/css")
	case strings.HasSuffix(path, ".html"):
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
	case strings.HasSuffix(path, ".ico"):
		w.Header().Set("Content-Type", "image/x-icon")
	default:
		w.Header().Set("Content-Type", "text/plain")
	}

	w.Write(data)
}

func handleServers(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")

	switch r.Method {
	case http.MethodGet:
		servers := make([]Server, 0, len(manager.servers))
		for _, s := range manager.servers {
			servers = append(servers, s)
		}
		json.NewEncoder(w).Encode(servers)

	case http.MethodPost:
		var server Server
		if err := json.NewDecoder(r.Body).Decode(&server); err != nil {
			http.Error(w, err.Error(), 400)
			return
		}

		if server.ID == "" {
			server.ID = fmt.Sprintf("srv_%d", len(manager.servers)+1)
			manager.servers[server.ID] = server
		} else {
			manager.servers[server.ID] = server
		}

		saveData()
		w.WriteHeader(201)
		json.NewEncoder(w).Encode(server)

	case http.MethodDelete:
		id := r.URL.Query().Get("id")
		if id != "" {
			delete(manager.servers, id)
			saveData()
		}
		w.WriteHeader(204)
	}
}

func handleProjects(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")

	switch r.Method {
	case http.MethodGet:
		projects := make([]Project, 0, len(manager.projects))
		for _, p := range manager.projects {
			projects = append(projects, p)
		}
		json.NewEncoder(w).Encode(projects)

	case http.MethodPost:
		var project Project
		if err := json.NewDecoder(r.Body).Decode(&project); err != nil {
			http.Error(w, err.Error(), 400)
			return
		}

		if project.ID == "" {
			project.ID = fmt.Sprintf("proj_%d", len(manager.projects)+1)
			manager.projects[project.ID] = project
		} else {
			manager.projects[project.ID] = project
		}

		saveData()
		w.WriteHeader(201)
		json.NewEncoder(w).Encode(project)

	case http.MethodDelete:
		id := r.URL.Query().Get("id")
		if id != "" {
			delete(manager.projects, id)
			saveData()
		}
		w.WriteHeader(204)
	}
}

func handleProjectData(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")

	id := r.URL.Path[len("/api/project/"):]
	project, ok := manager.projects[id]
	if !ok {
		http.Error(w, "Project not found", 404)
		return
	}

	server, _ := manager.servers[project.ServerID]

	json.NewEncoder(w).Encode(map[string]interface{}{
		"project": project,
		"server":  server,
	})
}

type WSMessage struct {
	Type string          `json:"type"`
	Data json.RawMessage `json:"data"`
}

type SSHConnectRequest struct {
	ServerID  string `json:"serverId"`
	ProjectID string `json:"projectId,omitempty"`
}

type SSHCommand struct {
	ConnID  string `json:"connId"`
	Command string `json:"command"`
}

type TerminalResize struct {
	ConnID int `json:"connId"`
	Cols   int `json:"cols"`
	Rows   int `json:"rows"`
}

func handleWebSocket(w http.ResponseWriter, r *http.Request) {
	conn, err := upgrader.Upgrade(w, r, nil)
	if err != nil {
		log.Printf("WebSocket升级失败: %v", err)
		return
	}
	defer conn.Close()

	connID := fmt.Sprintf("conn_%d", len(manager.wsConns)+1)
	manager.wsConns[connID] = conn
	manager.wsMutexes[connID] = &sync.Mutex{}

	defer func() {
		manager.mu.Lock()
		if stdin, ok := manager.stdinPipes[connID]; ok {
			stdin.Close()
		}
		if session, ok := manager.sessions[connID]; ok {
			session.Close()
		}
		if client, ok := manager.connections[connID]; ok {
			client.Close()
		}
		delete(manager.stdinPipes, connID)
		delete(manager.sessions, connID)
		delete(manager.connections, connID)
		delete(manager.wsConns, connID)
		delete(manager.wsMutexes, connID)
		manager.mu.Unlock()
	}()

	for {
		var msg WSMessage
		if err := conn.ReadJSON(&msg); err != nil {
			break
		}

		switch msg.Type {
		case "connect":
			handleSSHConnect(conn, connID, msg.Data)
		case "input":
			handleSSHInput(connID, msg.Data)
		case "resize":
			handleSSHResize(connID, msg.Data)
		case "disconnect":
			return
		}
	}
}

func handleSSHConnect(conn *websocket.Conn, connID string, data json.RawMessage) {
	wsMutex := manager.wsMutexes[connID]

	var req SSHConnectRequest
	if err := json.Unmarshal(data, &req); err != nil {
		sendError(conn, wsMutex, "Invalid request")
		return
	}

	server, ok := manager.servers[req.ServerID]
	if !ok {
		sendError(conn, wsMutex, "Server not found")
		return
	}

	authMethods := []ssh.AuthMethod{}
	if server.Password != "" {
		authMethods = append(authMethods, ssh.Password(server.Password))
	}
	if server.PrivateKey != "" {
		signer, err := ssh.ParsePrivateKey([]byte(server.PrivateKey))
		if err == nil {
			authMethods = append(authMethods, ssh.PublicKeys(signer))
		}
	}

	if len(authMethods) == 0 {
		sendError(conn, wsMutex, "No authentication method")
		return
	}

	port := server.Port
	if port == 0 {
		port = 22
	}

	config := &ssh.ClientConfig{
		User:            server.Username,
		Auth:            authMethods,
		HostKeyCallback: ssh.InsecureIgnoreHostKey(),
	}

	addr := fmt.Sprintf("%s:%d", server.Host, port)
	client, err := ssh.Dial("tcp", addr, config)
	if err != nil {
		sendError(conn, wsMutex, fmt.Sprintf("连接失败: %v", err))
		return
	}

	session, err := client.NewSession()
	if err != nil {
		client.Close()
		sendError(conn, wsMutex, fmt.Sprintf("创建会话失败: %v", err))
		return
	}

	session.Stdout = wsWriter{conn: conn, connID: connID, mutex: wsMutex}
	session.Stderr = wsWriter{conn: conn, connID: connID, mutex: wsMutex}

	if err := session.RequestPty("xterm", 80, 24, ssh.TerminalModes{
		ssh.ECHO:          1,
		ssh.TTY_OP_ISPEED: 14400,
		ssh.TTY_OP_OSPEED: 14400,
	}); err != nil {
		session.Close()
		client.Close()
		sendError(conn, wsMutex, fmt.Sprintf("请求PTY失败: %v", err))
		return
	}

	stdin, err := session.StdinPipe()
	if err != nil {
		session.Close()
		client.Close()
		sendError(conn, wsMutex, fmt.Sprintf("创建stdin pipe失败: %v", err))
		return
	}

	err = session.Shell()
	if err != nil {
		stdin.Close()
		session.Close()
		client.Close()
		sendError(conn, wsMutex, fmt.Sprintf("启动shell失败: %v", err))
		return
	}

	manager.mu.Lock()
	manager.connections[connID] = client
	manager.sessions[connID] = session
	manager.stdinPipes[connID] = stdin
	manager.mu.Unlock()

	sendJSON(conn, wsMutex, map[string]interface{}{
		"type": "connected",
		"data": map[string]string{
			"connId": connID,
			"server": server.Name,
		},
	})
}

type wsWriter struct {
	conn   *websocket.Conn
	connID string
	mutex  *sync.Mutex
}

func (w wsWriter) Write(p []byte) (int, error) {
	w.mutex.Lock()
	defer w.mutex.Unlock()
	if err := w.conn.WriteJSON(map[string]interface{}{
		"type": "output",
		"data": map[string]string{
			"connId": w.connID,
			"output": string(p),
		},
	}); err != nil {
		log.Printf("发送消息失败: %v", err)
	}
	return len(p), nil
}

func handleSSHInput(connID string, data json.RawMessage) {
	manager.mu.RLock()
	stdin, ok := manager.stdinPipes[connID]
	manager.mu.RUnlock()

	if !ok {
		return
	}

	var input struct {
		Data string `json:"data"`
	}
	json.Unmarshal(data, &input)

	stdin.Write([]byte(input.Data))
}

func handleSSHResize(connID string, data json.RawMessage) {
	manager.mu.RLock()
	session, ok := manager.sessions[connID]
	manager.mu.RUnlock()

	if !ok {
		return
	}

	var resize struct {
		Cols int `json:"cols"`
		Rows int `json:"rows"`
	}
	json.Unmarshal(data, &resize)

	session.WindowChange(resize.Rows, resize.Cols)
}

func sendJSON(conn *websocket.Conn, mutex *sync.Mutex, data interface{}) {
	if mutex != nil {
		mutex.Lock()
		defer mutex.Unlock()
	}
	if err := conn.WriteJSON(data); err != nil {
		log.Printf("发送消息失败: %v", err)
	}
}

func sendError(conn *websocket.Conn, mutex *sync.Mutex, msg string) {
	sendJSON(conn, mutex, map[string]interface{}{
		"type": "error",
		"data": map[string]string{
			"message": msg,
		},
	})
}
