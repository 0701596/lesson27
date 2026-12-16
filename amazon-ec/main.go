package main

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"golang.org/x/crypto/bcrypt"
	_ "golang.org/x/image/webp"
	"golang.org/x/term"
	"image"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"log"
	"math/big"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	_ "modernc.org/sqlite"
)

type Product struct {
	ID             int      `json:"id"`
	Name           string   `json:"name"`
	Price          int      `json:"price"`
	Stock          int      `json:"stock"`
	ImageFilename  string   `json:"image_filename"`
	ImageURL       string   `json:"image_url"`
	ImageFilenames []string `json:"image_filenames"`
	ImageURLs      []string `json:"image_urls"`
	IsActive       int      `json:"is_active"`
}

type OrderRequest struct {
	ProductID int `json:"product_id"`
	Quantity  int `json:"quantity"`
}

type OrderResponse struct {
	ID             int    `json:"id"`
	ProductName    string `json:"product_name"`
	Price          int    `json:"price"`
	Quantity       int    `json:"quantity"`
	CreatedAt      string `json:"created_at"`
	ShippingStatus string `json:"shipping_status"`
	PaymentStatus  string `json:"payment_status"`
}

type PaymentRequest struct {
	OrderIDs []int  `json:"order_ids"`
	Method   string `json:"method"`
}

var db *sql.DB

const (
	certFile = "cert.pem"
	keyFile  = "key.pem"
)

func main() {
	if len(os.Args) > 1 && os.Args[1] == "--set-admin" {
		setAdminCommand()
		return
	}

	httpPort := normalizePort(os.Getenv("HTTP_PORT"), ":8080")
	httpsPort := normalizePort(os.Getenv("HTTPS_PORT"), ":8443")

	// 証明書の検証・自動生成（AWS EC2 IMDSv2のパブリックIPv4対応含む）
	if err := ensureTLSCertificate(certFile, keyFile); err != nil {
		log.Fatalf("TLS証明書の準備に失敗しました: %v", err)
	}

	var err error
	db, err = sql.Open("sqlite", "./ec.db")
	if err != nil {
		log.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)

	initDB()

	mux := http.NewServeMux()
	// APIルーティング
	mux.HandleFunc("/api/products", getProductsHandler)
	mux.HandleFunc("/api/product", getProductDetailHandler)
	mux.HandleFunc("/api/orders", ordersHandler)
	mux.HandleFunc("/api/orders/cancel", cancelOrderHandler)
	mux.HandleFunc("/api/orders/return", returnOrderHandler)
	mux.HandleFunc("/api/payments", createPaymentHandler)
	mux.HandleFunc("/api/register", registerHandler)
	mux.HandleFunc("/api/login", loginHandler)
	mux.HandleFunc("/api/me", meHandler)
	mux.HandleFunc("/api/logout", logoutHandler)
	mux.HandleFunc("/api/admin/products", adminProductsHandler)
	mux.HandleFunc("/api/admin/product", adminProductHandler)
	mux.HandleFunc("/api/admin/upload", adminUploadHandler)
	mux.HandleFunc("/api/admin/shipments", adminShipmentsHandler)
	mux.HandleFunc("/api/admin/shipments/dispatch", adminDispatchHandler)
	mux.HandleFunc("/uploads/", http.StripPrefix("/uploads/", http.FileServer(http.Dir("./static/uploads"))).ServeHTTP)

	// 静的ファイルサーバー
	fs := http.FileServer(http.Dir("./static"))
	mux.Handle("/", fs)

	// 全レスポンスにセキュリティヘッダを付与するハンドラ
	securedHandler := securityHeadersMiddleware(mux)

	// HTTP -> HTTPS リダイレクトサーバーをゴルーチンで起動
	redirectHandler := securityHeadersMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host := r.Host
		if h, _, err := net.SplitHostPort(host); err == nil {
			host = h
		}
		if host == "" {
			host = "localhost"
		}
		targetHost := host
		if httpsPort != ":443" {
			targetHost = net.JoinHostPort(host, strings.TrimPrefix(httpsPort, ":"))
		}
		targetURL := "https://" + targetHost + r.URL.RequestURI()
		http.Redirect(w, r, targetURL, http.StatusTemporaryRedirect)
	}))

	go func() {
		fmt.Printf("HTTP redirect server starting on http://localhost%s -> https://localhost%s ...\n", httpPort, httpsPort)
		if err := http.ListenAndServe(httpPort, redirectHandler); err != nil {
			log.Fatalf("HTTPサーバー起動失敗: %v", err)
		}
	}()

	fmt.Printf("HTTPS server starting on https://localhost%s ...\n", httpsPort)
	if err := http.ListenAndServeTLS(httpsPort, certFile, keyFile, securedHandler); err != nil {
		log.Fatalf("HTTPSサーバー起動失敗: %v", err)
	}
}

func normalizePort(val, defaultPort string) string {
	val = strings.TrimSpace(val)
	if val == "" {
		return defaultPort
	}
	if !strings.HasPrefix(val, ":") {
		return ":" + val
	}
	return val
}

func securityHeadersMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		next.ServeHTTP(w, r)
	})
}

// EC2メタデータサービス(IMDSv2)から現在のパブリックIPv4を取得する（ローカル環境等では空文字を返す）
func getEC2PublicIPv4() string {
	client := &http.Client{Timeout: 800 * time.Millisecond}

	// 1. IMDSv2 トークン取得
	tokenReq, err := http.NewRequest(http.MethodPut, "http://169.254.169.254/latest/api/token", nil)
	if err != nil {
		return ""
	}
	tokenReq.Header.Set("X-aws-ec2-metadata-token-ttl-seconds", "60")
	tokenResp, err := client.Do(tokenReq)
	if err != nil {
		return ""
	}
	defer tokenResp.Body.Close()
	if tokenResp.StatusCode != http.StatusOK {
		return ""
	}
	tokenBytes, err := io.ReadAll(io.LimitReader(tokenResp.Body, 1024))
	if err != nil {
		return ""
	}
	token := strings.TrimSpace(string(tokenBytes))
	if token == "" {
		return ""
	}

	// 2. パブリックIPv4取得
	ipReq, err := http.NewRequest(http.MethodGet, "http://169.254.169.254/latest/meta-data/public-ipv4", nil)
	if err != nil {
		return ""
	}
	ipReq.Header.Set("X-aws-ec2-metadata-token", token)
	ipResp, err := client.Do(ipReq)
	if err != nil {
		return ""
	}
	defer ipResp.Body.Close()
	if ipResp.StatusCode != http.StatusOK {
		return ""
	}
	ipBytes, err := io.ReadAll(io.LimitReader(ipResp.Body, 256))
	if err != nil {
		return ""
	}
	ipStr := strings.TrimSpace(string(ipBytes))
	if net.ParseIP(ipStr) == nil {
		return ""
	}
	return ipStr
}

func ensureTLSCertificate(certPath, keyPath string) error {
	_, certErr := os.Stat(certPath)
	_, keyErr := os.Stat(keyPath)
	certExists := certErr == nil
	keyExists := keyErr == nil

	if certExists != keyExists {
		if !certExists {
			return fmt.Errorf("秘密鍵ファイル(%s)は存在しますが、証明書ファイル(%s)が見つかりません。両方削除して再起動するか、正しいペアを配置してください", keyPath, certPath)
		}
		return fmt.Errorf("証明書ファイル(%s)は存在しますが、秘密鍵ファイル(%s)が見つかりません。両方削除して再起動するか、正しいペアを配置してください", certPath, keyPath)
	}

	ec2IP := getEC2PublicIPv4()
	if ec2IP != "" {
		log.Printf("EC2パブリックIPv4を検出しました: %s", ec2IP)
	}

	if certExists && keyExists {
		// 既存証明書に現在のEC2パブリックIPv4が含まれているか確認
		if ec2IP == "" {
			return nil
		}
		hasIP, err := certContainsIP(certPath, ec2IP)
		if err != nil {
			return fmt.Errorf("既存証明書の読み込みに失敗しました: %w", err)
		}
		if hasIP {
			return nil
		}
		log.Printf("既存の証明書に現在のEC2パブリックIPv4 (%s) が含まれていないため、証明書を再生成します...", ec2IP)
	} else {
		log.Println("TLS証明書が見つからないため、開発用自己署名証明書を自動生成します...")
	}

	return generateSelfSignedCert(certPath, keyPath, ec2IP)
}

func certContainsIP(certPath, targetIP string) (bool, error) {
	data, err := os.ReadFile(certPath)
	if err != nil {
		return false, err
	}
	block, _ := pem.Decode(data)
	if block == nil {
		return false, errors.New("PEMブロックのデコードに失敗しました")
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return false, err
	}
	parsedTarget := net.ParseIP(targetIP)
	if parsedTarget == nil {
		return false, nil
	}
	for _, ip := range cert.IPAddresses {
		if ip.Equal(parsedTarget) {
			return true, nil
		}
	}
	return false, nil
}

func generateSelfSignedCert(certPath, keyPath, ec2IP string) error {
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return fmt.Errorf("秘密鍵の生成に失敗しました: %w", err)
	}

	serialLimit := new(big.Int).Lsh(big.NewInt(1), 128)
	serialNumber, err := rand.Int(rand.Reader, serialLimit)
	if err != nil {
		return fmt.Errorf("シリアル番号の生成に失敗しました: %w", err)
	}

	ipAddrs := []net.IP{net.ParseIP("127.0.0.1")}
	if ec2IP != "" {
		if parsed := net.ParseIP(ec2IP); parsed != nil {
			ipAddrs = append(ipAddrs, parsed)
		}
	}

	template := x509.Certificate{
		SerialNumber: serialNumber,
		Subject: pkix.Name{
			Organization: []string{"Akash Shop Dev"},
			CommonName:   "localhost",
		},
		NotBefore:             time.Now().Add(-1 * time.Hour),
		NotAfter:              time.Now().Add(365 * 24 * time.Hour),
		KeyUsage:              x509.KeyUsageKeyEncipherment | x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		DNSNames:              []string{"localhost"},
		IPAddresses:           ipAddrs,
	}

	derBytes, err := x509.CreateCertificate(rand.Reader, &template, &template, &priv.PublicKey, priv)
	if err != nil {
		return fmt.Errorf("証明書の生成に失敗しました: %w", err)
	}

	certOut, err := os.OpenFile(certPath, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0644)
	if err != nil {
		return fmt.Errorf("証明書ファイル(%s)の書き込みに失敗しました: %w", certPath, err)
	}
	if err := pem.Encode(certOut, &pem.Block{Type: "CERTIFICATE", Bytes: derBytes}); err != nil {
		certOut.Close()
		return fmt.Errorf("証明書のPEMエンコードに失敗しました: %w", err)
	}
	if err := certOut.Close(); err != nil {
		return fmt.Errorf("証明書ファイルのクローズに失敗しました: %w", err)
	}

	keyBytes, err := x509.MarshalECPrivateKey(priv)
	if err != nil {
		return fmt.Errorf("秘密鍵のマーシャルに失敗しました: %w", err)
	}
	keyOut, err := os.OpenFile(keyPath, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0600)
	if err != nil {
		return fmt.Errorf("秘密鍵ファイル(%s)の書き込みに失敗しました: %w", keyPath, err)
	}
	if err := pem.Encode(keyOut, &pem.Block{Type: "EC PRIVATE KEY", Bytes: keyBytes}); err != nil {
		keyOut.Close()
		return fmt.Errorf("秘密鍵のPEMエンコードに失敗しました: %w", err)
	}
	if err := keyOut.Close(); err != nil {
		return fmt.Errorf("秘密鍵ファイルのクローズに失敗しました: %w", err)
	}

	log.Printf("自己署名証明書を生成しました (%s, %s) SAN: localhost, 127.0.0.1 %s", certPath, keyPath, ec2IP)
	return nil
}

func initDB() {
	createProductsTable := `
	CREATE TABLE IF NOT EXISTS products (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		name TEXT NOT NULL,
		price INTEGER NOT NULL
	);`
	_, err := db.Exec(createProductsTable)
	if err != nil {
		log.Fatal("Failed to create products table:", err)
	}

	createOrdersTable := `
	CREATE TABLE IF NOT EXISTS orders (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		product_id INTEGER NOT NULL,
		quantity INTEGER NOT NULL,
		created_at DATETIME DEFAULT CURRENT_TIMESTAMP
	);`
	_, err = db.Exec(createOrdersTable)
	if err != nil {
		log.Fatal("Failed to create orders table:", err)
	}

	createPaymentsTable := `
	CREATE TABLE IF NOT EXISTS payments (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
        order_id INTEGER NOT NULL,
		amount INTEGER NOT NULL,
		method TEXT NOT NULL,
		status TEXT NOT NULL,
		created_at DATETIME DEFAULT CURRENT_TIMESTAMP
	);`
	_, err = db.Exec(createPaymentsTable)
	if err != nil {
		log.Fatal("Failed to create payments table:", err)
	}

	for _, query := range []string{
		`CREATE TABLE IF NOT EXISTS users (id INTEGER PRIMARY KEY AUTOINCREMENT, username TEXT UNIQUE NOT NULL, password_hash TEXT NOT NULL, created_at DATETIME DEFAULT CURRENT_TIMESTAMP)`,
		`CREATE TABLE IF NOT EXISTS sessions (token TEXT PRIMARY KEY, user_id INTEGER NOT NULL, created_at DATETIME DEFAULT CURRENT_TIMESTAMP)`,
	} {
		if _, err := db.Exec(query); err != nil {
			log.Fatal("顧客テーブル作成失敗: ", err)
		}
	}
	var userIDColumns int
	if err := db.QueryRow("SELECT COUNT(*) FROM pragma_table_info('orders') WHERE name = 'user_id'").Scan(&userIDColumns); err != nil {
		log.Fatal(err)
	}
	if userIDColumns == 0 {
		if _, err := db.Exec("ALTER TABLE orders ADD COLUMN user_id INTEGER"); err != nil {
			log.Fatal("注文テーブル移行失敗: ", err)
		}
	}
	for _, col := range []struct{ table, name, definition string }{
		{"products", "stock", "INTEGER NOT NULL DEFAULT 0"},
		{"products", "image_filename", "TEXT"},
		{"products", "image_filenames", "TEXT"},
		{"products", "is_active", "INTEGER NOT NULL DEFAULT 1"},
		{"users", "is_admin", "INTEGER NOT NULL DEFAULT 0"},
	} {
		var exists int
		if err := db.QueryRow("SELECT COUNT(*) FROM pragma_table_info('"+col.table+"') WHERE name = ?", col.name).Scan(&exists); err != nil {
			log.Fatal(err)
		}
		if exists == 0 {
			if _, err := db.Exec("ALTER TABLE " + col.table + " ADD COLUMN " + col.name + " " + col.definition); err != nil {
				log.Fatal("移行失敗: ", err)
			}
		}
	}
	var shippingColumn int
	if err := db.QueryRow("SELECT COUNT(*) FROM pragma_table_info('orders') WHERE name = ?", "shipping_status").Scan(&shippingColumn); err != nil {
		log.Fatal(err)
	}
	if shippingColumn == 0 {
		if _, err := db.Exec("ALTER TABLE orders ADD COLUMN shipping_status TEXT NOT NULL DEFAULT '受付'"); err != nil {
			log.Fatal("配送列移行失敗: ", err)
		}
	}
	var columnCount int
	if err := db.QueryRow("SELECT COUNT(*) FROM pragma_table_info('payments') WHERE name = 'order_id'").Scan(&columnCount); err != nil || columnCount != 1 {
		log.Fatal("paymentsテーブルにorder_idがありません。ec.dbをバックアップし、移行手順を確認してください")
	}
	var count int
	err = db.QueryRow("SELECT COUNT(*) FROM products").Scan(&count)
	if err == nil && count == 0 {
		insertQuery := `INSERT INTO products (name, price) VALUES 
			('ノートパソコン', 120000),
			('ワイヤレスマウス', 3500),
			('USBメモリ 64GB', 1200);`
		_, err = db.Exec(insertQuery)
		if err != nil {
			log.Println("Failed to insert initial products:", err)
		} else {
			log.Println("Initial products inserted successfully.")
		}
	}
}

func parseProductImages(single, multiJSON string) ([]string, []string) {
	var filenames []string
	if multiJSON != "" {
		_ = json.Unmarshal([]byte(multiJSON), &filenames)
	}
	if len(filenames) == 0 && single != "" {
		filenames = []string{single}
	}
	if len(filenames) > 3 {
		filenames = filenames[:3]
	}
	urls := make([]string, 0, len(filenames))
	for _, fn := range filenames {
		if fn != "" {
			urls = append(urls, productImageURL(fn))
		}
	}
	return filenames, urls
}

func getProductsHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	rows, err := db.Query("SELECT id, name, price, stock, COALESCE(image_filename, ''), COALESCE(image_filenames, ''), is_active FROM products WHERE is_active=1")
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	defer rows.Close()

	products := []Product{}
	for rows.Next() {
		var p Product
		var multiJSON string
		if err := rows.Scan(&p.ID, &p.Name, &p.Price, &p.Stock, &p.ImageFilename, &multiJSON, &p.IsActive); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		p.ImageFilenames, p.ImageURLs = parseProductImages(p.ImageFilename, multiJSON)
		if len(p.ImageFilenames) > 0 {
			p.ImageFilename = p.ImageFilenames[0]
			p.ImageURL = p.ImageURLs[0]
		}
		products = append(products, p)
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(products)
}

func getProductDetailHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	idStr := r.URL.Query().Get("id")
	if idStr == "" {
		http.Error(w, "Missing id parameter", http.StatusBadRequest)
		return
	}
	id, err := strconv.Atoi(idStr)
	if err != nil || id <= 0 {
		http.Error(w, "Invalid id parameter", http.StatusBadRequest)
		return
	}

	var p Product
	var multiJSON string
	err = db.QueryRow("SELECT id, name, price, stock, COALESCE(image_filename, ''), COALESCE(image_filenames, ''), is_active FROM products WHERE id = ? AND is_active=1", id).Scan(&p.ID, &p.Name, &p.Price, &p.Stock, &p.ImageFilename, &multiJSON, &p.IsActive)
	if err != nil {
		if err == sql.ErrNoRows {
			http.Error(w, "Product not found", http.StatusNotFound)
		} else {
			http.Error(w, err.Error(), http.StatusInternalServerError)
		}
		return
	}

	p.ImageFilenames, p.ImageURLs = parseProductImages(p.ImageFilename, multiJSON)
	if len(p.ImageFilenames) > 0 {
		p.ImageFilename = p.ImageFilenames[0]
		p.ImageURL = p.ImageURLs[0]
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(p)
}

func ordersHandler(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodPost:
		createOrderHandler(w, r)
	case http.MethodGet:
		getOrdersHandler(w, r)
	default:
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
	}
}

func createOrderHandler(w http.ResponseWriter, r *http.Request) {
	var req OrderRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "Invalid input", http.StatusBadRequest)
		return
	}

	if req.ProductID <= 0 || req.Quantity <= 0 {
		http.Error(w, "Invalid product_id or quantity", http.StatusBadRequest)
		return
	}

	stmt, err := db.Prepare("INSERT INTO orders (product_id, quantity, user_id) VALUES (?, ?, ?)")
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	defer stmt.Close()

	var userID interface{}
	if id, ok := currentUserID(r); ok {
		userID = id
	}
	result, err := stmt.Exec(req.ProductID, req.Quantity, userID)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	id, err := result.LastInsertId()
	if err != nil {
		http.Error(w, "注文ID取得失敗", 500)
		return
	}
	json.NewEncoder(w).Encode(map[string]interface{}{"id": id, "message": "注文しました"})
}

func getOrdersHandler(w http.ResponseWriter, r *http.Request) {
	userID, ok := currentUserID(r)
	if !ok {
		http.Error(w, "ログインが必要です", http.StatusUnauthorized)
		return
	}
	rows, err := db.Query(`SELECT orders.id, products.name, products.price, orders.quantity, orders.created_at, orders.shipping_status,
 CASE WHEN EXISTS(SELECT 1 FROM payments pay WHERE pay.order_id = orders.id AND pay.status = 'paid') THEN 'paid' ELSE 'unpaid' END
 FROM orders JOIN products ON orders.product_id = products.id
 WHERE orders.user_id = ? ORDER BY orders.id DESC`, userID)
	if err != nil {
		http.Error(w, "注文履歴取得失敗", 500)
		return
	}
	defer rows.Close()
	orders := []OrderResponse{}
	for rows.Next() {
		var o OrderResponse
		if err := rows.Scan(&o.ID, &o.ProductName, &o.Price, &o.Quantity, &o.CreatedAt, &o.ShippingStatus, &o.PaymentStatus); err != nil {
			http.Error(w, "注文履歴取得失敗", 500)
			return
		}
		orders = append(orders, o)
	}
	if err := rows.Err(); err != nil {
		http.Error(w, "注文履歴取得失敗", 500)
		return
	}
	writeJSON(w, http.StatusOK, orders)
}

func cancelOrderHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	userID, ok := currentUserID(r)
	if !ok {
		http.Error(w, "ログインが必要です", http.StatusUnauthorized)
		return
	}
	var req struct {
		OrderID int `json:"order_id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.OrderID <= 0 {
		http.Error(w, "Invalid order_id", http.StatusBadRequest)
		return
	}
	res, err := db.Exec(`UPDATE orders SET shipping_status = 'キャンセル済み'
 WHERE id = ? AND user_id = ? AND shipping_status = '受付'`, req.OrderID, userID)
	if err != nil {
		http.Error(w, "キャンセル処理に失敗しました", http.StatusInternalServerError)
		return
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		http.Error(w, "キャンセルできない注文です", http.StatusConflict)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"message": "注文をキャンセルしました"})
}

func returnOrderHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	userID, ok := currentUserID(r)
	if !ok {
		http.Error(w, "ログインが必要です", http.StatusUnauthorized)
		return
	}
	var req struct {
		OrderID int `json:"order_id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.OrderID <= 0 {
		http.Error(w, "Invalid order_id", http.StatusBadRequest)
		return
	}
	res, err := db.Exec(`UPDATE orders SET shipping_status = '返品申請中'
 WHERE id = ? AND user_id = ? AND shipping_status = '発送済み'`, req.OrderID, userID)
	if err != nil {
		http.Error(w, "返品申請に失敗しました", http.StatusInternalServerError)
		return
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		http.Error(w, "返品申請できない注文です", http.StatusConflict)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"message": "返品申請を受け付けました"})
}

func createPaymentHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", 405)
		return
	}
	var req PaymentRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "Invalid input", 400)
		return
	}
	if len(req.OrderIDs) == 0 || (req.Method != "credit" && req.Method != "bank" && req.Method != "cod") {
		http.Error(w, "Invalid payment parameters", 400)
		return
	}
	seen := map[int]bool{}
	for _, id := range req.OrderIDs {
		if id <= 0 || seen[id] {
			http.Error(w, "Invalid order IDs", 400)
			return
		}
		seen[id] = true
	}
	tx, err := db.Begin()
	if err != nil {
		http.Error(w, "Transaction error", 500)
		return
	}
	defer tx.Rollback()
	for _, id := range req.OrderIDs {
		var amount int64
		err := tx.QueryRow(`SELECT CAST(products.price AS INTEGER) * CAST(orders.quantity AS INTEGER)
   FROM orders JOIN products ON orders.product_id = products.id WHERE orders.id = ? AND orders.shipping_status != 'キャンセル済み'`, id).Scan(&amount)
		if errors.Is(err, sql.ErrNoRows) {
			http.Error(w, "Order not found or canceled", 404)
			return
		}
		if err != nil || amount <= 0 {
			http.Error(w, "Invalid order amount", 400)
			return
		}
		var count int
		if err := tx.QueryRow("SELECT COUNT(*) FROM payments WHERE order_id = ?", id).Scan(&count); err != nil {
			http.Error(w, "Payment check failed", 500)
			return
		}
		if count != 0 {
			http.Error(w, "Already paid", 409)
			return
		}
		if _, err := tx.Exec("INSERT INTO payments (order_id, amount, method, status) VALUES (?, ?, ?, 'paid')", id, amount, req.Method); err != nil {
			http.Error(w, "Payment insert failed", 500)
			return
		}
	}
	if err := tx.Commit(); err != nil {
		http.Error(w, "Payment commit failed", 500)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	json.NewEncoder(w).Encode(map[string]string{"message": "決済が完了しました", "status": "paid"})
}

func currentUserID(r *http.Request) (int64, bool) {
	cookie, err := r.Cookie("session_id")
	if err != nil || cookie.Value == "" {
		return 0, false
	}
	var id int64
	err = db.QueryRow("SELECT user_id FROM sessions WHERE token = ?", cookie.Value).Scan(&id)
	return id, err == nil
}

func registerHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", 405)
		return
	}
	var req struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if json.NewDecoder(r.Body).Decode(&req) != nil {
		http.Error(w, "Invalid JSON", 400)
		return
	}
	req.Username = strings.TrimSpace(req.Username)
	if req.Username == "" || len(req.Password) < 8 || len([]byte(req.Password)) > 72 {
		http.Error(w, "ユーザー名と8～72バイトのパスワードを入力してください", 400)
		return
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(req.Password), bcrypt.DefaultCost)
	if err != nil {
		http.Error(w, "登録処理失敗", 500)
		return
	}
	_, err = db.Exec("INSERT INTO users (username, password_hash) VALUES (?, ?)", req.Username, string(hash))
	if err != nil {
		http.Error(w, "ユーザー名が使用できません", 409)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	json.NewEncoder(w).Encode(map[string]string{"message": "会員登録しました"})
}

func loginHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", 405)
		return
	}
	var req struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if json.NewDecoder(r.Body).Decode(&req) != nil {
		http.Error(w, "Invalid JSON", 400)
		return
	}
	var id int64
	var hash string
	err := db.QueryRow("SELECT id, password_hash FROM users WHERE username = ?", strings.TrimSpace(req.Username)).Scan(&id, &hash)
	if err != nil || bcrypt.CompareHashAndPassword([]byte(hash), []byte(req.Password)) != nil {
		http.Error(w, "ユーザー名またはパスワードが違います", 401)
		return
	}
	random := make([]byte, 32)
	if _, err := rand.Read(random); err != nil {
		http.Error(w, "セッション作成失敗", 500)
		return
	}
	token := hex.EncodeToString(random)
	if _, err := db.Exec("INSERT INTO sessions (token, user_id) VALUES (?, ?)", token, id); err != nil {
		http.Error(w, "セッション保存失敗", 500)
		return
	}
	http.SetCookie(w, &http.Cookie{
		Name:     "session_id",
		Value:    token,
		Path:     "/",
		HttpOnly: true,
		Secure:   r.TLS != nil,
		SameSite: http.SameSiteLaxMode,
	})
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]string{"message": "ログインしました"})
}

func meHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "Method not allowed", 405)
		return
	}
	id, ok := currentUserID(r)
	if !ok {
		http.Error(w, "ログインしていません", 401)
		return
	}
	var username string
	if err := db.QueryRow("SELECT username FROM users WHERE id = ?", id).Scan(&username); err != nil {
		http.Error(w, "ユーザーが見つかりません", 401)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	var isAdmin int
	if err := db.QueryRow("SELECT is_admin FROM users WHERE id=?", id).Scan(&isAdmin); err != nil {
		http.Error(w, "認証エラー", 401)
		return
	}
	json.NewEncoder(w).Encode(map[string]interface{}{"id": id, "username": username, "is_admin": isAdmin == 1})
}

func logoutHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", 405)
		return
	}
	if cookie, err := r.Cookie("session_id"); err == nil {
		db.Exec("DELETE FROM sessions WHERE token = ?", cookie.Value)
	}
	http.SetCookie(w, &http.Cookie{
		Name:     "session_id",
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		HttpOnly: true,
		Secure:   r.TLS != nil,
		SameSite: http.SameSiteLaxMode,
	})
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]string{"message": "ログアウトしました"})
}

// ===== 第22回 商品管理（最大3枚画像対応） =====
func productImageURL(filename string) string {
	if filename == "" {
		return ""
	}
	return "/uploads/" + url.PathEscape(filename)
}

func requireAdmin(w http.ResponseWriter, r *http.Request) bool {
	id, ok := currentUserID(r)
	if !ok {
		http.Error(w, "ログインが必要です", http.StatusUnauthorized)
		return false
	}
	var admin int
	if err := db.QueryRow("SELECT is_admin FROM users WHERE id=?", id).Scan(&admin); err != nil || admin != 1 {
		http.Error(w, "管理者専用です", http.StatusForbidden)
		return false
	}
	if r.Method != http.MethodGet {
		origin := r.Header.Get("Origin")
		if origin == "" {
			http.Error(w, "Originヘッダーが必要です", 403)
			return false
		}
		u, err := url.Parse(origin)
		if err != nil || u.Host != r.Host || (u.Scheme != "http" && u.Scheme != "https") {
			http.Error(w, "Originが一致しません", 403)
			return false
		}
	}
	return true
}

func writeJSON(w http.ResponseWriter, status int, v interface{}) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func normalizeFilenamesInput(single string, list []string) ([]string, bool) {
	var result []string
	if len(list) > 0 {
		for _, fn := range list {
			fn = strings.TrimSpace(fn)
			if fn != "" {
				result = append(result, fn)
			}
		}
	} else if strings.TrimSpace(single) != "" {
		result = append(result, strings.TrimSpace(single))
	}
	if len(result) > 3 {
		return nil, false
	}
	for _, fn := range result {
		if !validImageFilename(fn) {
			return nil, false
		}
	}
	return result, true
}

func validImageFilename(filename string) bool {
	if filepath.Base(filename) != filename || strings.ContainsAny(filename, "/\\") {
		return false
	}
	if strings.HasSuffix(filename, ".webp") {
		if len(filename) != 37 {
			return false
		}
	} else if len(filename) != 36 {
		return false
	}
	if !strings.HasSuffix(filename, ".jpg") && !strings.HasSuffix(filename, ".png") && !strings.HasSuffix(filename, ".webp") {
		return false
	}
	if _, err := hex.DecodeString(filename[:32]); err != nil {
		return false
	}
	return true
}

func validProductFields(name string, price, stock int) bool {
	return name != "" && len([]byte(name)) <= 200 && price >= 0 && price <= 1000000000 && stock >= 0 && stock <= 1000000000
}

func adminProductsHandler(w http.ResponseWriter, r *http.Request) {
	if !requireAdmin(w, r) {
		return
	}
	switch r.Method {
	case http.MethodGet:
		rows, err := db.Query("SELECT id,name,price,stock,COALESCE(image_filename,''),COALESCE(image_filenames,''),is_active FROM products ORDER BY id DESC")
		if err != nil {
			http.Error(w, "取得失敗", 500)
			return
		}
		defer rows.Close()
		products := []Product{}
		for rows.Next() {
			var p Product
			var multiJSON string
			if err := rows.Scan(&p.ID, &p.Name, &p.Price, &p.Stock, &p.ImageFilename, &multiJSON, &p.IsActive); err != nil {
				http.Error(w, "取得失敗", 500)
				return
			}
			p.ImageFilenames, p.ImageURLs = parseProductImages(p.ImageFilename, multiJSON)
			if len(p.ImageFilenames) > 0 {
				p.ImageFilename = p.ImageFilenames[0]
				p.ImageURL = p.ImageURLs[0]
			}
			products = append(products, p)
		}
		writeJSON(w, 200, products)
	case http.MethodPost:
		var v struct {
			Name           string   `json:"name"`
			Price          int      `json:"price"`
			Stock          int      `json:"stock"`
			ImageFilename  string   `json:"image_filename"`
			ImageFilenames []string `json:"image_filenames"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16384)).Decode(&v); err != nil {
			http.Error(w, "入力形式が不正です", 400)
			return
		}
		v.Name = strings.TrimSpace(v.Name)
		filenames, ok := normalizeFilenamesInput(v.ImageFilename, v.ImageFilenames)
		if !validProductFields(v.Name, v.Price, v.Stock) || !ok {
			http.Error(w, "商品情報が不正です（画像は最大3枚までです）", 400)
			return
		}
		firstImg := ""
		var multiJSON interface{}
		if len(filenames) > 0 {
			firstImg = filenames[0]
			b, _ := json.Marshal(filenames)
			multiJSON = string(b)
		}
		res, err := db.Exec("INSERT INTO products(name,price,stock,image_filename,image_filenames,is_active) VALUES(?,?,?,?,?,1)",
			v.Name, v.Price, v.Stock, nullableFilename(firstImg), multiJSON)
		if err != nil {
			http.Error(w, "登録失敗", 500)
			return
		}
		id, _ := res.LastInsertId()
		writeJSON(w, 201, map[string]interface{}{"id": id})
	default:
		http.Error(w, "Method not allowed", 405)
	}
}

func nullableFilename(s string) interface{} {
	if s == "" {
		return nil
	}
	return s
}

func adminProductHandler(w http.ResponseWriter, r *http.Request) {
	if !requireAdmin(w, r) {
		return
	}
	id, err := strconv.Atoi(r.URL.Query().Get("id"))
	if err != nil || id <= 0 {
		http.Error(w, "IDが不正です", 400)
		return
	}
	switch r.Method {
	case http.MethodPut:
		var v struct {
			Name           string   `json:"name"`
			Price          int      `json:"price"`
			Stock          int      `json:"stock"`
			ImageFilename  string   `json:"image_filename"`
			ImageFilenames []string `json:"image_filenames"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16384)).Decode(&v); err != nil {
			http.Error(w, "入力形式が不正です", 400)
			return
		}
		v.Name = strings.TrimSpace(v.Name)
		filenames, ok := normalizeFilenamesInput(v.ImageFilename, v.ImageFilenames)
		if !validProductFields(v.Name, v.Price, v.Stock) || !ok {
			http.Error(w, "商品情報が不正です（画像は最大3枚までです）", 400)
			return
		}
		firstImg := ""
		var multiJSON interface{}
		if len(filenames) > 0 {
			firstImg = filenames[0]
			b, _ := json.Marshal(filenames)
			multiJSON = string(b)
		}
		res, err := db.Exec("UPDATE products SET name=?,price=?,stock=?,image_filename=?,image_filenames=? WHERE id=? AND is_active=1",
			v.Name, v.Price, v.Stock, nullableFilename(firstImg), multiJSON, id)
		if err != nil {
			http.Error(w, "更新失敗", 500)
			return
		}
		n, _ := res.RowsAffected()
		if n == 0 {
			http.Error(w, "商品がありません", 404)
			return
		}
		writeJSON(w, 200, map[string]string{"message": "更新しました"})
	case http.MethodDelete:
		res, err := db.Exec("UPDATE products SET is_active=0 WHERE id=? AND is_active=1", id)
		if err != nil {
			http.Error(w, "非表示処理失敗", 500)
			return
		}
		n, _ := res.RowsAffected()
		if n == 0 {
			http.Error(w, "商品がありません", 404)
			return
		}
		writeJSON(w, 200, map[string]string{"message": "非表示にしました"})
	default:
		http.Error(w, "Method not allowed", 405)
	}
}

func adminUploadHandler(w http.ResponseWriter, r *http.Request) {
	if !requireAdmin(w, r) {
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", 405)
		return
	}
	const maxImage = 5 << 20
	r.Body = http.MaxBytesReader(w, r.Body, maxImage+(1<<20))
	if err := r.ParseMultipartForm(1 << 20); err != nil {
		http.Error(w, "ファイルが大きすぎるか形式が不正です", 400)
		return
	}
	f, header, err := r.FormFile("image")
	if err != nil {
		http.Error(w, "画像がありません", 400)
		return
	}
	defer f.Close()
	if header.Size <= 0 || header.Size > maxImage {
		http.Error(w, "画像は5MB以下にしてください", 400)
		return
	}
	data, err := io.ReadAll(io.LimitReader(f, maxImage+1))
	if err != nil || len(data) > maxImage {
		http.Error(w, "画像が大きすぎます", 400)
		return
	}
	mime := http.DetectContentType(data)
	ext := ""
	switch mime {
	case "image/jpeg":
		ext = ".jpg"
	case "image/png":
		ext = ".png"
	case "image/webp":
		ext = ".webp"
	default:
		http.Error(w, "JPEG・PNG・WebPのみ使用できます", 400)
		return
	}
	cfg, format, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil || cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width > 8000 || cfg.Height > 8000 {
		http.Error(w, "画像データが不正です", 400)
		return
	}
	if (mime == "image/jpeg" && format != "jpeg") || (mime == "image/png" && format != "png") || (mime == "image/webp" && format != "webp") {
		http.Error(w, "画像形式が一致しません", 400)
		return
	}
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		http.Error(w, "保存失敗", 500)
		return
	}
	filename := hex.EncodeToString(b) + ext
	if err := os.MkdirAll("static/uploads", 0755); err != nil {
		http.Error(w, "保存失敗", 500)
		return
	}
	out, err := os.OpenFile(filepath.Join("static/uploads", filename), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0644)
	if err != nil {
		http.Error(w, "保存失敗", 500)
		return
	}
	_, err = out.Write(data)
	closeErr := out.Close()
	if err != nil || closeErr != nil {
		os.Remove(filepath.Join("static/uploads", filename))
		http.Error(w, "保存失敗", 500)
		return
	}
	writeJSON(w, 201, map[string]string{"image_filename": filename, "image_url": productImageURL(filename)})
}

func setAdminCommand() {
	if len(os.Args) != 3 {
		log.Fatal("使用方法: go run main.go --set-admin ユーザー名")
	}
	name := strings.TrimSpace(os.Args[2])
	if name == "" {
		log.Fatal("ユーザー名を指定してください")
	}
	var err error
	db, err = sql.Open("sqlite", "./ec.db")
	if err != nil {
		log.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	initDB()
	fmt.Print("管理者パスワード（画面には表示されません）: ")
	pass, err := term.ReadPassword(int(syscall.Stdin))
	fmt.Println()
	if err != nil {
		log.Fatal(err)
	}
	defer func() {
		for i := range pass {
			pass[i] = 0
		}
	}()
	if len(pass) < 12 || len(pass) > 72 {
		log.Fatal("管理者パスワードは12～72バイトにしてください")
	}
	hash, err := bcrypt.GenerateFromPassword(pass, bcrypt.DefaultCost)
	if err != nil {
		log.Fatal(err)
	}
	_, err = db.Exec("INSERT INTO users(username,password_hash,is_admin) VALUES(?,?,1)", name, string(hash))
	if err != nil {
		log.Fatal("管理者を作成できません。別のユーザー名を指定してください: ", err)
	}
	fmt.Println("管理者アカウントを作成しました。通常起動は go run main.go です")
}

// ===== 第23回 配送管理 =====
type ShipmentResponse struct {
	ID             int64  `json:"id"`
	ProductName    string `json:"product_name"`
	Quantity       int    `json:"quantity"`
	CreatedAt      string `json:"created_at"`
	ShippingStatus string `json:"shipping_status"`
	PaymentStatus  string `json:"payment_status"`
}

func adminShipmentsHandler(w http.ResponseWriter, r *http.Request) {
	if !requireAdmin(w, r) {
		return
	}
	if r.Method != http.MethodGet {
		http.Error(w, "Method not allowed", 405)
		return
	}
	rows, err := db.Query(`SELECT o.id,p.name,o.quantity,o.created_at,o.shipping_status,
 CASE WHEN EXISTS(SELECT 1 FROM payments pay WHERE pay.order_id=o.id AND pay.status='paid') THEN 'paid' ELSE 'unpaid' END
 FROM orders o JOIN products p ON p.id=o.product_id ORDER BY o.id DESC`)
	if err != nil {
		http.Error(w, "配送一覧取得失敗", 500)
		return
	}
	defer rows.Close()
	items := []ShipmentResponse{}
	for rows.Next() {
		var item ShipmentResponse
		if err := rows.Scan(&item.ID, &item.ProductName, &item.Quantity, &item.CreatedAt, &item.ShippingStatus, &item.PaymentStatus); err != nil {
			http.Error(w, "配送一覧取得失敗", 500)
			return
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		http.Error(w, "配送一覧取得失敗", 500)
		return
	}
	writeJSON(w, 200, items)
}

func adminDispatchHandler(w http.ResponseWriter, r *http.Request) {
	if !requireAdmin(w, r) {
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", 405)
		return
	}
	var req struct {
		OrderID int64 `json:"order_id"`
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil || req.OrderID <= 0 {
		http.Error(w, "有効なorder_idを指定してください", 400)
		return
	}
	result, err := db.Exec(`UPDATE orders SET shipping_status='発送済み'
 WHERE id=? AND shipping_status='受付'
 AND EXISTS(SELECT 1 FROM payments WHERE payments.order_id=orders.id AND payments.status='paid')`, req.OrderID)
	if err != nil {
		http.Error(w, "発送更新失敗", 500)
		return
	}
	n, err := result.RowsAffected()
	if err != nil {
		http.Error(w, "発送更新確認失敗", 500)
		return
	}
	if n != 1 {
		http.Error(w, "注文が存在しない、未決済、または発送済みです", 409)
		return
	}
	writeJSON(w, 200, map[string]interface{}{"order_id": req.OrderID, "shipping_status": "発送済み"})
}