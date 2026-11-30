# Xem trước các hình mới cho paper HG-LinUCB-D (bản tiếng Việt)

*Bản thử ngày 30/11/2026. Kế hoạch: `docs/thesis/ke-hoach-so-do-thuc-nghiem.md` (bản 2).*

- **Sinh lại:** `python make_figures.py --lang all`.
- **Số liệu:** chỉ lấy từ các bảng và đoạn văn của `paper-hg-d-vi.md` (mức A), chép trong `data/*.csv`; script so khớp lại với bài trước khi vẽ.
- **Kiểm tra tự động** (đạt cả bản vi và en): chữ không đè chữ, không đè đường dữ liệu hay khối màu, không tràn khung; chữ trong sơ đồ nằm trọn trong hộp.
- **Kích thước:** đúng khổ in của elsarticle 5p (một cột 252 pt, hai cột 522 pt). Ở đây hình được phóng to khoảng 1,8 lần để dễ đọc trên màn hình; chữ trong SVG đã chuyển thành đường viền nên phóng vẫn nét.
- **Mỗi hình có ba bản:** PDF cho Overleaf, SVG cho Markdown, PNG để xem nhanh. Bản tiếng Anh nằm cùng thư mục `out/`, đuôi `-en`.

Caption dưới mỗi hình là **bản nháp**, viết bám đúng lời của bài; chưa chèn vào paper.

---

## Hình 3 (hai cột, đặt ở Mục 8.1): thiết lập thí nghiệm

<img src="out/thiet-lap-vi.svg" width="100%" alt="Hình 3: cụm thí nghiệm và dòng thời gian một ô">

**Hình 3.** Thiết lập thí nghiệm.
**(a)** Năm worker là năm container Docker trên cùng một host. Chiều rộng mỗi khối tỉ lệ với hạn mức CPU, các ô vuông là slot. Ở mỗi kịch bản, hai worker (ô gạch chéo) chạy `stress-ng --cpu 3` bên trong container tới hết phiên. Hạn mức CPU, số slot và thông tin đăng ký của chúng không đổi.
**(b)** Một ô thí nghiệm là một phiên hai build trên cùng coordinator. Trạng thái học giữ từ build 1 sang build 2, và chỉ build 2 được đo.
- Tải nền được kích hoạt tại dispatch 101 (S1) hoặc 131 (S2), và được xác nhận đang chạy tại dispatch 105–108 hoặc 134–139.
- Khi build 2 bắt đầu, đã có 44–46 (S1) hoặc 13–16 (S2) dispatch diễn ra sau thời điểm xác nhận với γ = 0,80.
- Cửa sổ warm-start 1–100 chỉ áp dụng cho HG-LinUCB-D.

So với một tham chiếu không tiêm tải, tác vụ trên worker suy giảm ở build 2 có tỉ số trung vị gộp về thời gian biên dịch là 4,03. Con số này không kiểm soát mức đồng thời.

---

## Hình 4 (một cột, đặt ở Mục 8.3): hiệu thời gian build 2

<img src="out/delta-vi.svg" width="640" alt="Hình 4: biểu đồ rừng của Δ">

**Hình 4.** Hiệu thời gian build 2 giữa HG-LinUCB-D (γ = 0,80) và từng baseline.
- Chấm là trung vị hiệu theo khối Δ (âm nghĩa là D-0,80 nhanh hơn); thanh ngang là khoảng tin cậy bootstrap 95%.
- Khoảng tin cậy này là khoảng biên, chưa hiệu chỉnh Holm.
- Cột bên phải là phần trăm (không có khoảng tin cậy) và số khối D-0,80 nhanh hơn.

Mọi khoảng tin cậy đều nằm hẳn bên trái 0. Số liệu từ Bảng 5. Viết tắt: LL = LeastLoaded; D-0,98 = HG-LinUCB-D với γ = 0,98.

---

## Hình 5 (một cột, đặt ở Mục 8.4): tác vụ build 2 đi đâu

<img src="out/phan-bo-vi.svg" width="640" alt="Hình 5: phân bổ tác vụ build 2 theo worker">

**Hình 5.** Tỉ lệ trong 152 tác vụ build 2 mà mỗi worker nhận (trung bình qua các khối). Đoạn gạch chéo là worker suy giảm.
- Cột bên phải là tỉ lệ *trung vị gộp* tới hai worker suy giảm (Bảng 6). Vì trung vị khác trung bình, con số này không bằng tổng hai đoạn gạch chéo; ví dụ ở S1, D-0,80 có 2,6% so với 1,1 + 2,9 = 4,0%.
- LL gửi khoảng một phần tư build được đo tới cặp worker suy giảm.
- SED gửi hơn một phần ba, và không bao giờ dùng hai worker nhỏ nhất.
- D-0,80 dồn gần như toàn bộ build được đo về ba worker khỏe.

---

## Hình 6 (một cột, đặt ở Mục 8.4): tỉ lệ gửi tới worker suy giảm theo cửa sổ dispatch

<img src="out/theo-cua-so-vi.svg" width="640" alt="Hình 6: tỉ lệ gửi tới worker suy giảm theo cửa sổ 20 dispatch">

**Hình 6.** Tỉ lệ dispatch gửi tới worker suy giảm trong 160 dispatch đầu sau thời điểm xác nhận, theo cửa sổ 20 dispatch.
- Mỗi điểm là trung vị qua các khối của một cửa sổ, không phải quỹ đạo của một khối nào. Các điểm được dịch ngang nhẹ để không chồng lên nhau.
- Nền xám đánh dấu cửa sổ chứa lúc build 2 bắt đầu.
- Từ cửa sổ 21–40, D-0,80 ở mức 5% ở cả hai kịch bản; các cửa sổ sau dao động 0–10% (S1) và 0–2,5% (S2).
- LL và SED tiếp tục gửi khoảng một phần tư công việc trở lên.
- Trục ngang là số dispatch chứ không phải giây. Hình mô tả sự thay đổi phân bổ, không phải thời gian thích nghi đo chính thức.

Số liệu từ Bảng 7.

---

## Hình 7 (hai cột, đặt ở Mục 8.4): ba chỉ số mô tả của build 2

<img src="out/chi-so-mo-ta-vi.svg" width="100%" alt="Hình 7: ba chỉ số mô tả">

**Hình 7.** Ba chỉ số mô tả của build 2, lấy từ nhật ký chẩn đoán.
- **(a)** Trung vị khoảng cách $G_t$ giữa giá trị học được tốt nhất của nhóm worker khỏe và nhóm suy giảm, trên các quyết định có cả hai nhóm cùng rảnh. D-0,80 dùng 2.280 (S1) và 1.513 (S2) quyết định; D-0,98 dùng 2.166 và 1.386.
- **(b)** Tỉ lệ quyết định sau warm-start mà việc cộng số hạng khám phá đã đổi người thắng. Lần đổi có thể xảy ra giữa hai worker khỏe.
- **(c)** Số khối mà tác vụ hoàn tất cuối cùng của build 2 nằm ở worker suy giảm.

Các quan sát này nhất quán với việc giảm mức tiếp xúc với worker suy giảm góp phần vào lợi thế về thời gian build, nhưng không định lượng được bao nhiêu phần lợi ích đến từ mỗi thành phần điểm.

---

## Hình P2-a (một cột, đặt ở Mục 7.3, tuỳ chọn): độ dài trí nhớ

<img src="out/tri-nho-vi.svg" width="640" alt="Hình P2-a: trọng số tích luỹ theo số lần cập nhật">

**Hình P2-a.** Tỉ lệ tổng trọng số quan sát tiệm cận do $k$ kết quả gần nhất của một worker nắm giữ, $1-\gamma^k$.
- Trục ngang là số lần cập nhật của chính worker đó, không phải số dispatch toàn cụm.
- Đường cắt mức 50% tại chu kỳ bán rã: 3,1 lần cập nhật với γ = 0,80 và 34,3 lần với γ = 0,98.
- Với γ = 0,80, ba kết quả gần nhất chiếm 48,8% (khoảng 49%, như Mục 7.3).

Đây là tính chất đại số của trọng số, không phải thời gian thích nghi. Minh hoạ Bảng 4.

---

## Chưa có trong bản thử

- **Bản B của Hình 4** (thêm chấm hiệu ghép cặp của từng khối) và **hình P2-b**: cần dữ liệu thô S1/S2 từ máy tham chiếu.
- **Chèn vào paper:** chưa làm. Sẽ chèn vào `.md` và `.tex` sau khi bạn duyệt hình, rồi biên dịch thử bằng MiKTeX.
