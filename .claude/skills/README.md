# Skill dùng để viết quyển đồ án

Mở Claude Code trong repo này là các skill dưới đây tự có, không cần cài gì vào máy.

| Skill / lệnh | Dùng khi | Nguồn, giấy phép |
| --- | --- | --- |
| `do-an` | Quy cách PTIT (QĐ 4228), khung LaTeX, bìa, mục lục, biên dịch quyển | Viết cho repo này |
| `academic-prose` | Viết, sửa, rà văn phong học thuật tiếng Việt/Anh, các gate quét văn AI | [mxuanvan02/academic-prose](https://github.com/mxuanvan02/academic-prose), MIT (xem `academic-prose/LICENSE`) |
| `bachelor-thesis-planning`, `-writing`, `-review` | Lập kế hoạch, viết từ bằng chứng thật, rà 5 gate, luyện bảo vệ | [hungdn1701/bachelor-thesis-skill](https://github.com/hungdn1701/bachelor-thesis-skill) v0.4.0, CC-BY-4.0 |
| `/thesis-idea`, `/thesis-plan`, `/thesis-write`, `/thesis-review`, `/thesis-defense`, `/thesis-final`, `/thesis-feedback` | Lệnh tắt gọi bộ bachelor-thesis (trong `.claude/commands/`) | như trên |

Plugin [academic-research-skills](https://github.com/Imbad0202/academic-research-skills) (tra cứu tài liệu, kiểm tra trích dẫn, phản biện giả lập) không chép vào đây vì lớn và hay cập nhật. `.claude/settings.json` khai báo nó, Claude Code sẽ hỏi cài khi mở repo lần đầu.

## Cần cài thêm cho `academic-prose`

Các script gate của `academic-prose` chạy bằng Python 3 và cần vài thư viện:

```bash
pip install -r .claude/skills/academic-prose/requirements.txt
```

## Cập nhật

Các bản ở đây là bản chép, không tự cập nhật. Muốn lấy bản mới thì chép lại từ repo gốc; thư mục `evals/`, `tests/` của bản gốc đã được bỏ bớt cho gọn.
