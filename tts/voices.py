# 能用的英文声音（Kokoro v1.0：a 美音、b 英音，f 女声，值表示是不是英音）。
# 中文采用离线预生成的只读音频包 zh-audio.db（后端按 zf_001 直接返回），不经过 vocab-tts 容器。
# 后端 tts.go 里的 ttsVoices 和前端 speech.ts 里的 ttsVoice 要和这里一致。
VOICES = {"af_heart": False, "bf_emma": True}
