# Как выбрать версию для измерения

Все команды выполняются из корня форка на ветке `hw1`. Каждый worktree получает отдельную копию исходников. Патчи восстанавливают файлы из промежуточных Go-образов первоначального эксперимента. Для исходной V4 и оптимизации 1 бинарники `/out/soldout` этих сборок побайтово совпали с `/soldout` запущенных образов.

```sh
git worktree add --detach ../hw1-baseline b38d1b7
git worktree add --detach ../hw1-psp b38d1b7
git worktree add --detach ../hw1-transfer b38d1b7
git -C ../hw1-baseline apply "$PWD/hw/hw1/artifacts/v4/versions/baseline.patch"
git -C ../hw1-psp apply "$PWD/hw/hw1/artifacts/v4/versions/psp.patch"
```

| Каталог | Версия |
|---|---|
| `../hw1-baseline/soldout` | Исходная V4, ожидание PSP внутри транзакции, передача двумя SQL |
| `../hw1-psp/soldout` | Ожидание снаружи, передача двумя SQL |
| `../hw1-transfer/soldout` | Ожидание снаружи, передача одним SQL |
| `soldout/` текущей ветки | Исправления после ревью |

Запускайте одну версию за раз, с отдельным Compose-проектом и свежей базой для каждого замера. Из соответствующего `soldout/` выполните [подготовку 1 200 первичных билетов и k6](../baseline/README.md#как-повторить). Если подготовка прервалась, начните со свежего проекта и нового файла фикстур. При замере отдельных передач примените к обеим сравниваемым копиям [измерительный патч](../transfer-sql/measurement.patch) из корня каждого worktree командой `git apply --directory=soldout /полный/путь/к/measurement.patch`.
