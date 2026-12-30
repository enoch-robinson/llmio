package privacy

func childPath(parent, key string, index bool) string {
	if len(parent) > 200 {
		return parent
	}
	if !index {
		switch key {
		case "inlineData", "inline_data", "image_url", "source", "image_id", "file_id", "fileData", "file_data", "previous_response_id", "cachedContent", "cached_content", "conversation", "encrypted_content", "encryptedContent", "encrypted_reasoning", "audio", "input_audio", "video", "video_url", "file_url", "file_uri", "fileUri", "input_file", "audio_url", "image", "container_id", "prompt_id", "vector_store_ids", "remote_url", "messages", "content", "system", "text", "input", "output", "prompt", "role", "tools", "tool_calls", "function", "arguments", "parameters", "instructions", "parts", "contents", "name", "description", "data", "metadata", "password", "api_key", "authorization", "token", "email", "url", "model", "result", "tool_result", "type", "db_password", "secret", "value":
		default:
			key = "*"
		}
	}
	return parent + "/" + key
}
