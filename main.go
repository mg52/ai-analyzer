package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/redis/go-redis/v9"
)

type Input struct {
	Endpoint string `json:"endpoint,omitempty"`
	Content  string `json:"content"`
}

type Message struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

type ChatRequest struct {
	Model    string    `json:"model"`
	Stream   bool      `json:"stream"`
	Messages []Message `json:"messages"`
}

type ChatResponse struct {
	Message Message `json:"message"`
}

type PromptResponse struct {
	Prompt string `json:"prompt"`
}

type ScoreResponse struct {
	Score int `json:"score"`
}

var (
	rdb *redis.Client
	ctx = context.Background()
)

func initRedis() {
	addr := os.Getenv("REDIS_ADDR")
	if addr == "" {
		addr = "localhost:6379"
	}

	rdb = redis.NewClient(&redis.Options{
		Addr:     addr,
		Password: os.Getenv("REDIS_PASSWORD"),
	})

	if err := rdb.Ping(ctx).Err(); err != nil {
		log.Fatalf("cannot connect to Redis: %v", err)
	}

	log.Println("connected to Redis")
}

func getModel() string {
	model := os.Getenv("OLLAMA_MODEL")
	if model == "" {
		model = "gemma3:4b"
	}
	return model
}

func getOllamaURL() string {
	host := os.Getenv("OLLAMA_HOST")
	if host == "" {
		host = "localhost"
	}
	port := os.Getenv("OLLAMA_PORT")
	if port == "" {
		port = "11434"
	}
	return fmt.Sprintf("http://%s:%s/api/chat", host, port)
}

func callOllama(reqBody ChatRequest) (*ChatResponse, error) {
	b, err := json.Marshal(reqBody)
	if err != nil {
		return nil, fmt.Errorf("error marshaling request: %w", err)
	}

	client := &http.Client{Timeout: 5 * time.Minute}
	apiURL := getOllamaURL()

	resp, err := client.Post(apiURL, "application/json", bytes.NewReader(b))
	if err != nil {
		return nil, fmt.Errorf("error contacting ollama: %w", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("error reading ollama response: %w", err)
	}

	if resp.StatusCode/100 != 2 {
		return nil, fmt.Errorf("ollama returned status %d: %s", resp.StatusCode, string(body))
	}

	var ar ChatResponse
	if err := json.Unmarshal(body, &ar); err != nil {
		return nil, fmt.Errorf("invalid model response shape: %w", err)
	}

	return &ar, nil
}

// POST /generate
func generate(w http.ResponseWriter, r *http.Request) {
	var in Input
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		http.Error(w, "invalid JSON", http.StatusBadRequest)
		return
	}

	if in.Endpoint == "" {
		http.Error(w, "missing endpoint", http.StatusBadRequest)
		return
	}

	model := getModel()

	systemInstruction := `You are a prompt generator. Your task is to create an effective, detailed, and precise prompt for a given task: <TASK-HERE>

In the generated prompt, include the following instructions:

You will receive an input string and process it according to the given task. Your response must be only a single integer from 0 to 100 — no words, symbols, or extra characters.
0 = worst, bad, negative, or pessimistic outcome.
100 = best, good, positive, or optimistic outcome.
Values in between should reflect the intensity between these extremes.

Ensure the resulting prompt is clear, professional, and optimized for the specified task. The prompt should guide the model to accurately interpret and score the input based on the task's intent, handling nuances such as context, tone, intensity, and subtle variations in meaning. Make sure the prompt is properly understandable by LLM. Do not include Input, Output placeholders. Do not write anything else. Only print the prompt itself.`

	combined := strings.ReplaceAll(systemInstruction, "<TASK-HERE>", in.Content)

	reqBody := ChatRequest{
		Model:  model,
		Stream: false,
		Messages: []Message{
			{Role: "user", Content: combined},
		},
	}

	ar, err := callOllama(reqBody)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}

	finalPrompt := ar.Message.Content

	// SAVE TO REDIS
	redisKey := "prompt:" + in.Endpoint
	if err := rdb.Set(ctx, redisKey, finalPrompt, 0).Err(); err != nil {
		http.Error(w, "Redis error: "+err.Error(), http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(PromptResponse{Prompt: finalPrompt})
}

// POST /analyze/{endpoint}
func analyzeDynamic(w http.ResponseWriter, r *http.Request) {
	endpoint := strings.TrimPrefix(r.URL.Path, "/analyze/")
	if endpoint == "" {
		http.Error(w, "missing endpoint", http.StatusBadRequest)
		return
	}

	redisKey := "prompt:" + endpoint

	// GET PROMPT FROM REDIS
	savedPrompt, err := rdb.Get(ctx, redisKey).Result()
	if err == redis.Nil {
		http.Error(w, "prompt not found", http.StatusNotFound)
		return
	} else if err != nil {
		http.Error(w, "Redis error: "+err.Error(), http.StatusInternalServerError)
		return
	}

	var in Input
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		http.Error(w, "invalid JSON", http.StatusBadRequest)
		return
	}

	combined := savedPrompt + " Input: " + in.Content

	reqBody := ChatRequest{
		Model:  getModel(),
		Stream: false,
		Messages: []Message{
			{Role: "user", Content: combined},
		},
	}

	ar, err := callOllama(reqBody)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}

	re := regexp.MustCompile(`[0-9]+`)
	match := re.FindString(ar.Message.Content)
	if match == "" {
		match = "0"
	}

	var score int
	fmt.Sscanf(match, "%d", &score)

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(ScoreResponse{Score: score})
}

func listPrompts(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	var cursor uint64
	var keys []string
	var err error

	for {
		var batch []string
		batch, cursor, err = rdb.Scan(ctx, cursor, "prompt:*", 100).Result()
		if err != nil {
			http.Error(w, "Redis error: "+err.Error(), http.StatusInternalServerError)
			return
		}
		keys = append(keys, batch...)
		if cursor == 0 {
			break
		}
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]interface{}{
		"keys":  keys,
		"count": len(keys),
	})
}

func getPrompt(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	endpoint := strings.TrimPrefix(r.URL.Path, "/prompt/")
	if endpoint == "" {
		http.Error(w, "missing endpoint", http.StatusBadRequest)
		return
	}

	key := "prompt:" + endpoint

	value, err := rdb.Get(ctx, key).Result()
	if err == redis.Nil {
		http.Error(w, "prompt not found", http.StatusNotFound)
		return
	}
	if err != nil {
		http.Error(w, "Redis error: "+err.Error(), http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]interface{}{
		"endpoint": endpoint,
		"prompt":   value,
	})
}

func updatePrompt(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPut {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	endpoint := strings.TrimPrefix(r.URL.Path, "/prompt/")
	if endpoint == "" {
		http.Error(w, "missing endpoint", http.StatusBadRequest)
		return
	}

	var body struct {
		Prompt string `json:"prompt"`
	}

	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, "invalid JSON", http.StatusBadRequest)
		return
	}

	if body.Prompt == "" {
		http.Error(w, "prompt text required", http.StatusBadRequest)
		return
	}

	key := "prompt:" + endpoint

	if err := rdb.Set(ctx, key, body.Prompt, 0).Err(); err != nil {
		http.Error(w, "Redis error: "+err.Error(), http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]interface{}{
		"status":   "updated",
		"endpoint": endpoint,
	})
}

// DELETE /prompt/{endpoint}
func deletePrompt(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodDelete {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	endpoint := strings.TrimPrefix(r.URL.Path, "/prompt/")
	if endpoint == "" {
		http.Error(w, "missing endpoint", http.StatusBadRequest)
		return
	}

	key := "prompt:" + endpoint

	// Check if exists
	_, err := rdb.Get(ctx, key).Result()
	if err == redis.Nil {
		http.Error(w, "prompt not found", http.StatusNotFound)
		return
	}
	if err != nil {
		http.Error(w, "Redis error: "+err.Error(), http.StatusInternalServerError)
		return
	}

	// Delete
	if err := rdb.Del(ctx, key).Err(); err != nil {
		http.Error(w, "Redis delete error: "+err.Error(), http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]interface{}{
		"status":   "deleted",
		"endpoint": endpoint,
	})
}

func enableCORS(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Access-Control-Allow-Methods", "GET, PUT, POST, DELETE, OPTIONS")
		w.Header().Set("Access-Control-Allow-Headers", "Content-Type")

		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusOK)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func main() {
	initRedis()

	mux := http.NewServeMux()

	mux.HandleFunc("/generate", generate)
	mux.HandleFunc("/analyze/", analyzeDynamic)
	mux.HandleFunc("/prompts", listPrompts)
	mux.HandleFunc("/prompt/", func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			getPrompt(w, r)
		case http.MethodPut:
			updatePrompt(w, r)
		case http.MethodDelete:
			deletePrompt(w, r)
		default:
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		}
	})
	mux.HandleFunc("/update", updatePrompt)
	mux.HandleFunc("/health", func(w http.ResponseWriter, _ *http.Request) {
		w.Write([]byte("OK"))
	})

	handler := enableCORS(mux)

	port := os.Getenv("SERVICE_PORT")
	if port == "" {
		port = "8080"
	}

	log.Println("listening on :" + port)
	log.Fatal(http.ListenAndServe(":"+port, handler))
}
