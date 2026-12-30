---
name: compare-csv
description: 比较两份 UTF-8 CSV 导出结果是否逐行一致，忽略行序，保留重复次数。适合检查格式转换、导出或批量处理前后有没有遗漏、多出或改动的行。
---

在需要核对完整行时，使用本目录下的 `scripts/compare.py`。传入两份已获准读取的文件路径。

```sh
python3 scripts/compare.py before.csv after.csv
```

首行是表头。表头相同且顺序相同时才比较，空格、大小写和数字格式都参与比较。结果仅含行数。`removed` 和 `added` 分别是减少和增加的行数，一行被改写会各记一次。用 `before - removed + added = after` 复核。

如需按编号定位修改，先确认唯一键和比较规则。无法解析、超出内存预算或表头不一致时，说明原因，保留原件。
