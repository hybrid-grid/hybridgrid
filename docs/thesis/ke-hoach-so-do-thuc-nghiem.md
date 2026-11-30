# Kế hoạch bổ sung sơ đồ và biểu đồ cho phần thực nghiệm (paper HG-LinUCB-D)

*Bản 2, ngày 30/11/2026, chưa thực hiện. Áp dụng cho `paper-hg-d-vi.md/.tex` (làm trước) và
`paper-hg-d-en.md/.tex` (sinh từ cùng script sau khi chốt hình), tại commit `e2601ae`.*

*Bản 2 sửa theo review của một agent Claude Opus 5.5 (chỉ đọc, ngày 30/11). Thay đổi chính so với bản 1:
- bỏ hình lưới Latin và hình kiểm tra mức suy giảm;
- gộp hai sơ đồ thiết lập thành một;
- sửa các câu thông điệp vượt quá những gì bài khẳng định;
- dùng đúng kích thước cột của elsarticle 5p, giới hạn số `figure*`;
- mở rộng bộ kiểm tra chèn đè.*

## 1. Mục tiêu và tiêu chí đạt

Phần thực nghiệm (Mục 7–8) hiện chỉ có bảng. Mục tiêu là thêm hình giúp người đọc nắm được **thí nghiệm được
dựng thế nào** và **kết quả trông ra sao**. Một hình chỉ coi là xong khi đạt cả bảy tiêu chí:

1. **Dễ hiểu:** đọc riêng hình và caption là nắm được thông điệp. Mỗi hình một thông điệp, nêu ở câu đầu caption.
2. **Đủ chi tiết:** có trục, đơn vị, nhãn, nguồn số liệu (bảng nào của bài, hoặc dữ liệu thô nào).
3. **Khớp số liệu:** mọi số vẽ ra khớp với bảng và văn bản của bài. Script tự kiểm tra.
4. **Không nói quá bài:** thông điệp và caption chỉ dùng những nhận định bài đã viết, cùng mức thận trọng
   (mô tả hay suy diễn; S2 là "giữ lại một phần"; kịch bản chọn qua pilot). Không bố cục nào (mũi tên, thứ tự
   ô) được gợi quan hệ nhân quả mà bài không khẳng định.
5. **Hiển thị giống nhau ở Markdown và Overleaf:** một nguồn sinh cả hai bản.
6. **Không chèn đè:** chữ không đè chữ, không đè dữ liệu, không tràn khung; các đường dữ liệu trùng nhau
   vẫn phân biệt được. Kiểm tra tự động, rồi kiểm tra bằng mắt.
7. **Đọc được khi in đen trắng:** màu không phải kênh duy nhất phân biệt các nhóm.

## 2. Ràng buộc kỹ thuật và cách đáp ứng

| Ràng buộc | Cách đáp ứng |
|---|---|
| Overleaf không render Mermaid; Mermaid trên GitHub tự xếp bố cục nên hay đè chữ tiếng Việt dài | Hình mới không dùng Mermaid hay TikZ. Mọi hình, kể cả sơ đồ, vẽ bằng một script Python (matplotlib) với toạ độ cố định |
| Một nguồn cho hai nơi | Script xuất `*.pdf` (vector, cho `\includegraphics`) và `*.svg` (cho Markdown) từ cùng một lệnh vẽ, kèm `*.png` 200 dpi để xem nhanh |
| Font khác nhau giữa máy xem làm lệch kích thước chữ | SVG xuất với `svg.fonttype = 'path'` (chữ thành đường viền), PDF nhúng font (`pdf.fonttype = 42`) |
| Kích thước elsarticle 5p hai cột (log MiKTeX: `\textwidth` = 522 pt, `\columnwidth` = 252 pt) | Vẽ đúng kích thước in: một cột 252/72,27 = **3,487 in**, hai cột 522/72,27 = **7,223 in**. LaTeX chèn với `width=\columnwidth` / `\textwidth` nên tỉ lệ đúng 1:1. Chữ trong hình 7–8 pt |
| `figure*` trong bản hai cột chỉ nằm ở đầu trang, sớm nhất là trang sau chỗ khai báo; Mục 8 đã có 3 `table*` | **Tối đa 2 `figure*`**, còn lại là hình một cột. Khai báo `\begin{figure*}` trong nguồn sớm hơn đoạn dẫn hình. Biên dịch thử cục bộ bằng MiKTeX (đã có trên máy) để kiểm tra vị trí trôi |
| Hình một cột hiển thị chỉ khoảng 335 px trên GitHub/VS Code, chữ 7 pt còn khoảng 9 px | Markdown chèn bằng `<img src="…" width="…">` với độ rộng khoảng 1,8 lần khổ in (chữ là path nên phóng vẫn nét). Nền trắng đặc, không trong suốt, để không mất chữ ở chế độ tối của GitHub |
| Tiếng Việt và định dạng số | Font sans đủ dấu tiếng Việt, gọn hơn DejaVu Sans (Noto Sans hoặc Liberation Sans, giấy phép OFL), commit file font cạnh script để build tái lập được. Chuẩn hoá mọi chuỗi về NFC. Bản vi dùng dấu thập phân phẩy, dấu trừ U+2212. `mathtext.fontset` khớp font chữ cho γ, Δ, $G_t$ |
| Hai ngôn ngữ | Mỗi hình có bản `-vi` và `-en` từ một bảng nhãn; bộ kiểm tra chèn đè chạy cho cả hai, vì độ dài chuỗi khác nhau |
| Tái lập | Ghim phiên bản matplotlib trong `requirements.txt` (venv riêng, máy này chưa cài matplotlib). Cố định `svg.hashsalt`, đặt `metadata={'Date': None}`, để build lại không đổi file. Lớp dữ liệu dày dùng `rasterized=True` để file nhỏ |

**Quy tắc chống đè:**
- `constrained_layout`. Chú giải đặt ngoài vùng vẽ.
- Tối đa 4 chuỗi mỗi ô. Viết tắt định nghĩa trong caption: LL, SED, D-0,98, D-0,80.
- Không xoay nhãn trục quá 30°.
- Đường dữ liệu có thể trùng giá trị thì dùng marker khác hình cộng dịch ngang nhỏ, hoặc tách ô (small multiples).
- **Kiểm tra tự động** (build thất bại nếu vi phạm), có đệm 1 pt:
  - chữ giao chữ;
  - chữ đè dữ liệu (kiểm theo path của từng đường trong toạ độ hiển thị, không dùng hộp bao của cả đường);
  - chữ đè patch hoặc legend;
  - chữ tràn khỏi hình;
  - với sơ đồ: chữ phải nằm trọn trong hộp chứa nó.

  Danh sách cho phép (whitelist) chỉ dành cho các chỗ chèn có chủ đích, ví dụ nhãn bên trong thanh.
- **Kiểm tra bằng mắt:** xem PNG đúng kích thước in, cả bản vi và en.

**Quy tắc màu:**
- **Bảng 1, cho bộ lập lịch:** mỗi bộ một màu cố định trong mọi hình, theo Okabe-Ito. D-0,80 màu đậm nhất.
- **Bảng 2, cho worker** (dùng trong hình cụm và hình phân bổ): thang xám theo năng lực, worker suy giảm thêm gạch chéo và viền đậm.

Hai bảng màu không bao giờ dùng chung trong một ô.

## 3. Nguồn số liệu: hai mức

| Mức | Nguồn | Tình trạng |
|---|---|---|
| **A** | Số đã công bố trong bài: Bảng 4–7, độ lệch chuẩn và mốc dispatch (Mục 8.1, 8.3), $G_t$, tỉ lệ đổi người thắng, số khối kết thúc ở worker suy giảm (Mục 8.4) | Có sẵn. Chép vào `fig/hgd/data/*.csv`, mỗi file ghi bảng hoặc đoạn nguồn |
| **B** | Dữ liệu thô của lượt chạy đóng băng S1 (15 khối) và S2 (10 khối): `results.csv`, `order_log.csv`, task log JSONL có nhật ký chẩn đoán ứng viên, sự kiện drift | **Chưa có** trong repo và trên máy này; nằm trên máy tham chiếu (`D:\bench-work\out\…`). Khi chép về thì: nén vào `experiments/` theo cách của `tn1-tn2/`, kèm manifest SHA-256 (bài đã hứa công bố dữ liệu); lọc bỏ baseline bị lược trước khi vẽ |

Không dùng dữ liệu pilot (`experiments/pilot-hidden/`) cho bất kỳ hình nào.

## 4. Danh sách hình

Tổng cộng **tối đa 6 hình mới**: 5 hình P1 và 1 hình P2 (chọn sau). Đánh số tiếp sau Hình 1–2.

### Hình 3 (P1, mức A, `figure*`): thiết lập thí nghiệm. Gộp hai ô (a) và (b).

**(a) Cụm và cách tiêm suy giảm.**
- Một khung **host** bao toàn bộ (5 container trên một máy, không phải cụm nhiều máy; xem giới hạn 4 ở Mục 9.3).
- Bên trong khung, từ trái sang phải: builder (2 CPU, `ninja -j3`) → coordinator (0,25 CPU) → 5 worker.
  Kích thước khối worker tỉ lệ hạn mức CPU 0,5 / 0,6 / 0,8 / 1,0 / 1,1. Mỗi khối vẽ số ô slot 1 / 2 / 2 / 2 / 3.
- Hai hàng cho S1 (w4, w5 suy giảm; 2,1/4,0 lõi; 5/10 slot) và S2 (w3, w5; 1,9/4,0 lõi; 5/10 slot).
  Worker suy giảm có nhãn `stress-ng --cpu 3`, kèm ghi chú "năng lực khai báo và số slot không đổi".
- Không đặt số "≈ 4 lần" lên sơ đồ. Caption nêu đúng như bài: tỉ số trung vị gộp 4,03 so với một tham chiếu
  riêng không tiêm tải, không kiểm soát mức đồng thời.

**(b) Dòng thời gian một ô thí nghiệm.**
- Trục ngang là số thứ tự dispatch 1…304 (build 1: 1–152; build 2, vùng được đo: 153–304).
- Mốc: kích hoạt suy giảm (101 ở S1, 131 ở S2); dải xác nhận (105–108 và 134–139, trên mọi bộ lập lịch);
  ranh giới build.
- Warm-start 1–100 vẽ thành dải riêng có nhãn **"chỉ HG-LinUCB-D"** (LL và SED không có warm-start).
- Số dispatch sau xác nhận khi build 2 bắt đầu: dùng dải trên mọi bộ lập lịch **44–47 (S1) và 13–18 (S2)**,
  suy từ $k$ = 45–48 và 14–19 ở Bảng 7. Không dùng số riêng của γ = 0,80.
- Ghi chú: coordinator khởi động lại mỗi ô; trạng thái học giữ từ build 1 sang build 2.

**Thông điệp:** bộ lập lịch thấy năm worker như cũ, nhưng hai worker đã chậm đi; build 2 được đo sau khi bộ
học đã có dữ liệu về sự suy giảm, và S2 cho ít dữ liệu đó hơn S1.

### Hình 4 (P1, mức A, một cột): biểu đồ rừng (forest plot) của Δ

- Sáu hàng (S1, S2 × LL, SED, D-0,98). Chấm là Δ trung vị, thanh ngang là KTC 95%, đường dọc tại 0.
  **Trục x chứa 0, không cắt trục.**
- Nhãn bên phải mỗi hàng: % và số khối nhanh hơn (15/15, 10/10).
- Tiêu đề nhóm ghi "S2 (giữ lại một phần)".
- Caption nêu: KTC bootstrap biên, chưa hiệu chỉnh Holm; cột % không có KTC; số liệu từ Bảng 5.
- **Bản B** (khi có dữ liệu thô): thêm chấm mờ cho hiệu ghép cặp của từng khối. Bản này thay luôn cho hình
  "thời gian build theo từng khối" của bản 1.

### Hình 5 (P1, mức A, một cột): tác vụ build 2 đi đâu

- Thanh nằm xếp chồng, mỗi thanh một bộ lập lịch, chia 5 đoạn theo worker (bảng màu worker, đoạn suy giảm gạch chéo).
  Hai ô S1, S2 xếp dọc.
- Các đoạn là **trung bình** (Bảng 6). Con số "tới worker suy giảm" là **trung vị gộp**, nên ghi tách khỏi thanh,
  có nhãn rõ "trung vị gộp: 2,6%". Caption giải thích vì sao nó khác tổng hai đoạn (ví dụ 4,0 so với 2,6 ở S1).
- Thông điệp như bài: LL gửi khoảng một phần tư tới cặp suy giảm; SED hơn một phần ba và không dùng w1, w2;
  D-0,98 ít hơn LL khoảng một phần ba; D-0,80 dồn gần hết về ba worker khỏe.
- `checks.py` có dung sai làm tròn, vì tổng mỗi hàng ra 99,9–100,1.

### Hình 6 (P1, mức A, một cột): tỉ lệ gửi tới worker suy giảm theo cửa sổ dispatch

- Hai ô S1, S2 xếp dọc. Trục ngang: cửa sổ 20 dispatch sau xác nhận (1–20 … 141–160). Trục dọc: %, từ 0.
- Bốn đường bậc thang, marker khác hình, dịch ngang nhỏ để LL và D-0,98 không trùng nhau (cùng 25% ở S1,
  các cửa sổ 21–40 và 81–100).
- Dải dọc mờ đánh dấu cửa sổ chứa lúc build 2 bắt đầu (41–60 ở S1, 1–20 ở S2).
- **Không có đường tham chiếu 50% slot**, và không có nhận định "LL bám theo slot".
- Thông điệp dùng đúng lời bài: từ cửa sổ 21–40, D-0,80 ở 5% ở cả hai kịch bản; các cửa sổ sau 0–10% (S1)
  và 0–2,5% (S2); LL và SED tiếp tục gửi khoảng một phần tư trở lên.
- Caption: trung vị theo từng cửa sổ qua các khối, không phải quỹ đạo của một khối; trục là số dispatch,
  không phải giây; không phải thời gian thích nghi đo chính thức. Số liệu từ Bảng 7.
- **Giữ nguyên Bảng 7** (văn bản dẫn trực tiếp số của bảng). Nếu thiếu chỗ thì chuyển bảng ra phụ lục, không xoá.

### Hình 7 (P1, mức A, một cột hoặc `figure*` thứ hai): ba chỉ số mô tả của build 2

Tiêu đề trung tính. Ba ô nhỏ ngang hàng, **không có mũi tên hay thứ tự gợi nhân quả**:
- **(a)** Trung vị $G_t$: 0,0645 / 0,0600 (D-0,80) so với 0,0196 / 0,0262 (D-0,98). Caption ghi số quyết định:
  2.280 / 1.513 so với 2.166 / 1.386.
- **(b)** % quyết định mà số hạng khám phá đổi người thắng: 2,0 / 1,6 so với 18,4 / 19,7. Không dùng chữ
  "khám phá nhầm" (đổi người thắng có thể xảy ra giữa hai worker khỏe).
- **(c)** Tỉ lệ khối mà tác vụ hoàn tất cuối cùng nằm ở worker suy giảm, ghi nhãn k/n:
  D-0,80 1/15 và 3/10; D-0,98 12/15 và 8/10; LL 9/15 và 9/10; SED 15/15 và 10/10.

Caption chép lại hai ý của bài: các quan sát "nhất quán với việc giảm mức tiếp xúc với worker suy giảm góp phần
vào lợi thế", và "không định lượng được bao nhiêu phần lợi ích đến từ mỗi thành phần".

### Hình P2 (chọn 1 trong 2 sau khi xong P1)

**P2-a (mức A, một cột): trọng số tích luỹ của các kết quả gần nhất (Mục 7.3).**
- Đường $1-\gamma^k$ cho γ = 0,80 và 0,98. Trục x là **số lần cập nhật của chính worker đó** (không phải
  dispatch; không đánh dấu mốc 152).
- Đường cắt 50% đúng tại chu kỳ bán rã 3,1 và 34,3; điểm $k = 3$ cho 48,8%.
- Thông điệp theo lời bài: với γ = 0,80, ba kết quả gần nhất chiếm khoảng 49% trọng số; với γ = 0,98, worker
  dùng thường xuyên vẫn mang phần lớn lịch sử của một build.

**P2-b (mức B): biểu đồ làn (swimlane) hoặc bản tổng hợp.**
- Ưu tiên **bản tổng hợp** vì ít rủi ro chọn lọc: với mọi khối, vẽ thời điểm hoàn tất cuối cùng của build 2
  và worker chứa tác vụ đó, cho 4 bộ lập lịch.
- Nếu vẫn vẽ swimlane một khối, quy tắc chọn khối chốt ngay tại đây, trước khi mở dữ liệu:
  - chọn khối S1 có Δ(D-0,80 − LL) gần trung vị nhất;
  - nếu hoà, lấy khối có chỉ số nhỏ hơn.

  Thông điệp viết có điều kiện. Caption ghi "LL kết thúc ở worker suy giảm ở 9/15 khối S1", và ghi rõ các làn
  con theo slot là phần tái dựng.

### Đã bỏ so với bản 1

| Hình | Lý do |
|---|---|
| Lưới hình vuông Latin | Buộc phải vẽ baseline bị lược; bản minh hoạ không thêm thông tin |
| Kiểm tra mức suy giảm | Phương pháp khác với cách bài tính 4,03. Chỉ làm lại nếu tái lập đúng phương pháp, có dữ liệu 5 khối tham chiếu |
| Thời gian build theo từng khối (riêng) | Gộp vào bản B của Hình 4 |
| Hình cho Mục 6 và TN1–TN2 | Giao thức khác, dễ nhầm khi đặt cạnh kết quả HG-D |

## 5. Tổ chức mã và file

```
docs/thesis/fig/hgd/
  make_figures.py      # python make_figures.py [--lang vi|en|all] [--raw <thư mục dữ liệu thô>]
  style.py             # kích thước 252/522 pt, font, hai bảng màu, bảng nhãn vi/en, định dạng số
  checks.py            # so khớp số với .md và .tex (vi, en; cả hai cách viết số); kiểm tra chèn đè; glyph; NFC
  fonts/               # file font OFL dùng cho hình
  data/                # CSV mức A, mỗi file có dòng ghi nguồn
  out/                 # figNN-<tên>-{vi,en}.{pdf,svg,png}
  requirements.txt
```

- Hình mức B tự bỏ qua (kèm cảnh báo) khi không có `--raw`.
- `checks.py` kiểm thêm các ràng buộc số học: 105 + 48 = 108 + 45 = 153 và 134 + 19 = 139 + 14 = 153
  (build 2 bắt đầu ở dispatch 153); tổng slot 10; mỗi kịch bản 5/10 slot suy giảm.
- **Markdown:** `<img src="fig/hgd/out/figNN-…-vi.svg" width="…" alt="…">` rồi caption in đậm theo kiểu Hình 1–2.
- **LaTeX:** `figure` / `figure*` với `\includegraphics[width=\columnwidth]{…pdf}`, `\caption`, `\label{fig:…}`, vị trí `[t]`.
- **Văn bản:** thêm một câu dẫn hình ở đoạn tương ứng. Giữ nguyên mọi bảng và mọi số, nhận định của bài.

## 6. Các bước thực hiện

1. Dựng venv, cài matplotlib, chọn và commit font. Viết `style.py`, `checks.py` (so khớp số và chèn đè).
   Thử trên Hình 4, ở cả hai ngôn ngữ.
2. Làm Hình 4, 5, 6, 7, rồi Hình 3 (sơ đồ, tốn công nhất).
3. Xem PNG đúng kích thước in; sửa đến khi qua cả kiểm tra tự động lẫn bằng mắt.
4. Chèn vào `paper-hg-d-vi.md` và `.tex`. Biên dịch cục bộ bằng MiKTeX: kiểm tra không tràn lề, `figure*` không
   trôi quá xa, hình nằm đúng mục. Xem Markdown trên VS Code và GitHub, cả nền sáng lẫn tối.
5. Nhờ review (agent Opus) toàn bộ hình và câu dẫn trước khi làm bản en.
6. Sinh bản en, chèn vào `paper-hg-d-en.md/.tex`, biên dịch lại.
7. Khi có dữ liệu thô: bản B của Hình 4, và P2-b nếu chọn.

## 7. Câu hỏi còn cần người dùng chốt

1. Ai chép được dữ liệu thô S1/S2 (cả 5 khối tham chiếu) từ máy tham chiếu? Đề xuất: nén vào `experiments/`
   kèm checksum.
2. Đồng ý tối đa 6 hình mới (5 P1 + 1 P2) không? Tên tạp chí trong `.tex` vẫn là placeholder, chưa biết giới hạn trang.
3. Hình P2 chọn P2-a (trọng số, làm được ngay) hay P2-b (cần dữ liệu thô)?
