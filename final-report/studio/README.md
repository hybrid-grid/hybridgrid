# Studio đồ án

Một trang web chạy trên máy để viết quyển đồ án cùng agent lập trình (Claude Code hoặc omp):

- **Bên phải** là PDF của `final-report/bao-cao`. Lưu bất kỳ file `.tex` (hay hình) nào thì Studio tự build lại bằng Tectonic và tải lại PDF, giữ nguyên chỗ đang xem.
- **Bên trái** là khung chat với agent chọn ở ô cạnh nút ＋ (Claude Code hoặc omp), ghi tiếp vào một session có sẵn hoặc mở session mới. Lịch sử hiện đủ suy nghĩ, kế hoạch, các bước gọi công cụ (bấm để xem lệnh, diff, kết quả) và ảnh.
- **Bôi đen** một đoạn trên PDF rồi bấm *Đưa vào chat* (⌘L), hoặc **khoanh vùng** (phím R) để gửi kèm tin nhắn. Agent nhận được số trang, chương/mục, file `.tex` và dòng có khả năng chứa đoạn đó, nội dung chữ và ảnh chụp vùng.
- **Nhánh git**: nút nhánh ở góc trái cho xem và chuyển giữa các nhánh dựng từ `final-report` (kể cả nhánh trên `origin` của người khác), hoặc tạo nhánh mới từ `final-report`, để mỗi người làm một nhánh rồi merge.
- **Bối cảnh hội thoại**: hội thoại mới có ô *Hội thoại này để làm gì?*. Tin nhắn đầu tiên luôn kèm một khối `<studio-context>` gồm mục đích, tên đề tài, thư mục nguồn, nhánh git và người làm, để mở lại hội thoại ở Studio hay Claude Code chỗ khác vẫn biết nó để làm gì. Mục đích cũng là tên hội thoại trong danh sách.
- **Push**: nút ↑ mở bảng chọn file: xem diff từng file, tick đúng file muốn commit (mặc định chọn hết phần `final-report/` và skill/lệnh dùng chung trong `.claude/`), rồi commit + push nhánh lên origin. File khác trong repo (code hệ thống, `settings.local.json`) không bị đụng tới. Không bao giờ force push; nếu origin có commit mới hơn, Studio hỏi merge về trước.
- **Sơ đồ UML**: viết sơ đồ PlantUML vào `bao-cao/hinh/uml/*.puml` (kèm `!include vp-style.puml` để có kiểu Visual Paradigm). Lưu file là Studio dịch thành TikZ `.tex` rồi build lại; trong chương dùng `\SoDoUML{ten}`. Lần đầu Studio tự tải PlantUML (~26 MB) vào `vendor/`; cần Java 17+.
- **Chọn model**: nút model cạnh nút đính kèm. Danh sách lấy từ `omp models` (hoặc alias `sonnet`/`opus`/`haiku` của Claude), áp dụng cho lượt tiếp theo và nhớ riêng theo từng agent.
- **Xin quyền**: khi agent cần chạy lệnh chưa được cho phép sẵn, khung chat hiện thẻ *Cho phép / Luôn cho phép / Từ chối* — cả Claude lẫn omp. omp chạy ở chế độ RPC nên Studio trả lời hộp thoại quyền của nó; "luôn cho phép" có hiệu lực trong lúc Studio chạy. Đặt `STUDIO_OMP_ARGS="--auto-approve"` nếu muốn omp khỏi hỏi.
- **Lỗi build**: khi Tectonic lỗi, panel đỏ dưới thanh PDF liệt kê từng lỗi dạng `file:dòng: thông báo`; bấm một lỗi để đưa vào ô nhắn nhờ agent sửa, kèm nút xem log đầy đủ.
- **Phiên trò chuyện**: ô tìm trong menu session; nút ✎ đổi tên, nút 🗑 xoá (Studio đổi tên file session chứ không xoá hẳn, khôi phục lại được). ⌘/Ctrl+Enter gửi tin từ bất kỳ đâu, Esc dừng lượt đang chạy.

## Cần có

| Công cụ | Cài |
| --- | --- |
| Node.js 20 trở lên | <https://nodejs.org> |
| Tectonic (biên dịch XeLaTeX) | `brew install tectonic` (macOS) hoặc xem <https://tectonic-typesetting.github.io> |
| Claude Code CLI, đã đăng nhập (nếu dùng Claude) | `npm install -g @anthropic-ai/claude-code`, chạy `claude` một lần để đăng nhập |
| omp CLI, đã đăng nhập (nếu dùng omp) | <https://omp.sh> |
| git | có sẵn trong repo |
| Java 17+ (để vẽ sơ đồ PlantUML) | `brew install openjdk@17` (macOS) hoặc <https://adoptium.net> |

## Chạy

```bash
cd final-report/studio
npm install
npm start            # mở http://localhost:4600
```

Tùy chọn:

```bash
node server.mjs --port 4700                 # đổi cổng
node server.mjs --session <session-id>      # mặc định ghi tiếp session này
node server.mjs --agent omp                 # agent mặc định cho hội thoại mới (claude | omp)
```

Biến môi trường:

| Biến | Mặc định | Ý nghĩa |
| --- | --- | --- |
| `STUDIO_AGENT` | `claude` | Agent mặc định cho hội thoại mới: `claude` hoặc `omp` |
| `STUDIO_PERMISSION_MODE` | `acceptEdits` | Chế độ quyền cho Claude (tự sửa file, lệnh khác hỏi qua thẻ) |
| `STUDIO_OMP_ARGS` | `--approval-mode write` | Cờ thêm cho `omp --mode rpc`. Mặc định chỉ cho đọc/sửa/ghi tệp, còn lệnh shell hiện thẻ xin quyền; đặt `--auto-approve` để khỏi hỏi |
| `STUDIO_ALLOWED_TOOLS` | Read, Edit, Write, Glob, Grep, tectonic, ls, grep, cat, sed -n | Công cụ được tự chạy không hỏi, cách nhau dấu phẩy |
| `STUDIO_BASE_BRANCH` | `final-report` | Nhánh gốc của báo cáo |

## Ghi chú

- Session Claude nằm ở `~/.claude/projects/<đường dẫn repo>/`, session omp ở `~/.omp/agent/sessions/<đường dẫn repo>/`, trên **máy mỗi người**, nên danh sách cuộc trò chuyện chỉ có session của máy đang chạy Studio. Session của agent nào thì mở lại bằng agent đó (Studio tự nhận ra).
- Đừng chat vào cùng một session ở hai nơi một lúc (Studio và CLI ở chỗ khác): cả hai cùng ghi vào một lịch sử.
- "Nhánh dựng từ `final-report`" là các nhánh chứa commit đầu tiên tạo thư mục `final-report/`. Đổi nhánh dùng `git switch`: thay đổi chưa commit đi theo, git từ chối nếu chúng bị đè, và Studio hiện lỗi đó.
- Dòng nguồn đi kèm đoạn bôi đen là ước đoán bằng cách so chữ với các file `.tex`. Chữ sinh từ macro (ví dụ tên đề tài trên bìa) sẽ không tìm ra dòng.
- `.snips/` chứa ảnh các vùng đã khoanh, không đưa lên git.

## Cấu trúc

| File | Vai trò |
| --- | --- |
| `server.mjs` | HTTP server: build tự động + lỗi có cấu trúc, SSE, gọi `claude -p` (stream-json) hoặc `omp --mode rpc` (dịch sự kiện và trả lời hộp thoại quyền), lịch sử/sửa session cả hai agent, git (diff, push chọn file), model, định vị nguồn |
| `public/index.html`, `style.css` | Giao diện |
| `public/app.js` | Xem PDF (pdf.js), bôi đen/khoanh vùng, chat, menu nhánh và session |
| `public/render.js` | Vẽ luồng hội thoại: markdown, suy nghĩ, công cụ, kế hoạch, ảnh, thẻ xin quyền |
