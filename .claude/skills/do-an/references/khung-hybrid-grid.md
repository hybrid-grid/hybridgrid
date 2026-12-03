# Khung đồ án Hybrid-Grid (bản đề xuất, cần chốt với GVHD)

## Thông tin đề tài

Các mục `[...]` chưa có nguồn xác nhận; hỏi nhóm trước khi điền, không tự suy.

| Trường | Giá trị | Nguồn |
| --- | --- | --- |
| Tên đề tài | Hybrid-Grid: Hệ thống biên dịch phân tán trên cụm máy không đồng nhất | nhóm chốt 03/12/2026 |
| Thành viên | 1. B22DCCN310 Lê Đức Hiếu; 2. B22DCCN430 Nguyễn Trung Kiên; 3. B22DCCN021 Lương Tuấn Anh | nhóm chốt 03/12/2026 |
| GVHD | PGS. TS. Nguyễn Trọng Khánh | lời cảm ơn trong bài báo, cần xác nhận |
| Chuyên ngành | Công nghệ thông tin (suy từ mã DCCN) | cần xác nhận |
| Khóa | 2022 – 2027 (suy từ mã B22) | cần xác nhận |
| Lớp | [...] | cần hỏi |
| Thành phố – năm | Hà Nội – 2026 | cần xác nhận năm in |
| Phân công (Mẫu 3) | [...] | cần hỏi |

Mọi giá trị trên nằm ở một chỗ: `final-report/bao-cao/cauhinh/thong-tin.tex`. Sửa ở đó, không sửa rải rác.

Tên đề tài có dấu hai chấm (`Hybrid-Grid: ...`). Đây là tên do nhóm chốt; giữ nguyên, không áp quy tắc bỏ dấu hai chấm của `academic-prose` cho tên đề tài.

## Nguồn nội dung

- Bài báo: `final-report/Paper_Hybrid_Grid/hgd-overleaf/paper-hg-d-vi.tex` (và bản `-en`), hình trong `fig/hgd/out/`.
- Mã nguồn và tài liệu repo: `CLAUDE.md`, `AGENTS.md`, `docs/` (đặc biệt `docs/architecture.md`, các báo cáo benchmark), `proto/`, `internal/`.
- Số liệu chỉ lấy từ bài báo, nhật ký thí nghiệm hoặc benchmark có trong repo; ghi rõ nguồn dưới bảng/hình.

## Khung chương đề xuất

Bài báo chỉ phủ phần lập lịch; quyển đồ án cần thêm phân tích, thiết kế và cài đặt toàn hệ thống.

**MỞ ĐẦU** — lý do chọn đề tài (build C/C++ lớn mất nhiều giờ, máy trạm dùng chung), mục đích, tình hình nghiên cứu (distcc, Bazel RBE, Incredibuild, ccache), đối tượng và phạm vi, phương pháp nghiên cứu, kết cấu đồ án.

**CHƯƠNG 1. TỔNG QUAN VỀ BIÊN DỊCH PHÂN TÁN VÀ BÀI TOÁN LẬP LỊCH**
- 1.1 Quy trình biên dịch C/C++ và chi phí build (tiền xử lý, đơn vị dịch, liên kết)
- 1.2 Các hệ build phân tán và cache trình biên dịch hiện có
- 1.3 Lập lịch trên cụm không đồng nhất (R||Cmax, P2C, SED, HEFT)
- 1.4 Multi-armed bandit, contextual bandit, LinUCB và bandit không dừng
- 1.5 Học máy cho lập lịch hệ thống
- 1.6 Kết chương

**CHƯƠNG 2. PHÂN TÍCH VÀ THIẾT KẾ HỆ THỐNG HYBRID-GRID**
- 2.1 Yêu cầu chức năng và phi chức năng
- 2.2 Kiến trúc tổng thể (hgbuild, hg-coord, hg-worker, hg-dashboard; gRPC, mDNS)
- 2.3 Vòng đời một tác vụ biên dịch và cache theo nội dung
- 2.4 Đường dispatch tuần tự hóa, circuit breaker, fallback cục bộ
- 2.5 Build dự án (Flutter, Unity, tsc, rustc) qua BuildDirect và content store
- 2.6 Bảo mật (token, TLS/mTLS) và khả năng quan sát (Prometheus, OpenTelemetry, nhật ký tác vụ)
- 2.7 Kết chương

**CHƯƠNG 3. BỘ LẬP LỊCH HỌC HG-LINUCB VÀ HG-LINUCB-D**
- 3.1 Phát biểu bài toán và mô hình hóa phần thưởng
- 3.2 HG-LinUCB: mô hình riêng từng worker, warm-start, phạt tải
- 3.3 Các yêu cầu triển khai R1–R4
- 3.4 Kết quả trên cụm ổn định và câu hỏi về worker suy giảm
- 3.5 HG-LinUCB-D: cơ chế quên theo đồng hồ riêng từng worker
- 3.6 Kết chương

**CHƯƠNG 4. CÀI ĐẶT, TRIỂN KHAI VÀ ĐÁNH GIÁ**
- 4.1 Môi trường cài đặt và triển khai (Go, Docker, ứng dụng desktop, image theo vai trò)
- 4.2 Giao diện dashboard và công cụ dòng lệnh
- 4.3 Kiểm thử (đơn vị, tích hợp, chaos, tải)
- 4.4 Thiết lập thí nghiệm lập lịch (abseil-cpp, 5 worker, S1/S2, hình vuông Latin)
- 4.5 Kết quả và phân tích nhật ký phân bổ
- 4.6 Hiệu năng tổng thể (benchmark trong `docs/`)
- 4.7 Kết chương

**KẾT LUẬN, KIẾN NGHỊ** — kết quả đạt được, hạn chế, hướng phát triển (thăm dò lại định kỳ, tự chọn γ, cụm nhiều host thật).

**TÀI LIỆU THAM KHẢO** — chuyển danh mục của bài báo sang ba nhóm Tiếng Việt / Tiếng Anh / Website theo Mẫu 11.

**PHỤ LỤC** — giao diện protobuf, cấu hình, hướng dẫn cài đặt, bảng số liệu thô.
