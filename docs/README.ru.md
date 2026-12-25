---
title: "Модуль csi-nfs"
description: "Модуль csi-nfs: общие концепции и положения."
---

Модуль `csi-nfs` предоставляет CSI-драйвер для управления NFS-томами в Kubernetes.
С его помощью можно создавать PersistentVolume на NFS-сервере через [кастомные ресурсы NFSStorageClass](./cr.html#nfsstorageclass).

## Основные возможности

Модуль `csi-nfs` предоставляет следующие возможности:

- Создание PersistentVolume на базе NFS через кастомный ресурс NFSStorageClass.
- Поддержка режимов доступа RWO и RWX, включая RWX в Deckhouse Virtualization Platform.
- Ограничение монтирования томов выбранными узлами кластера через [параметр `workloadNodes`](./cr.html#nfsstorageclass-v1alpha1-spec-workloadnodes).
- Поддержка режима RPC-with-TLS (`tls` / `mtls`) для подключений к NFS-серверу (в коммерческих редакциях DKP).
- Очистка данных тома перед удалением PV с помощью [параметра `volumeCleanup`](./cr.html#nfsstorageclass-v1alpha1-spec-volumecleanup) (в коммерческих редакциях DKP).

{{< alert level="info" >}}
StorageClass для CSI-драйвера `nfs.csi.k8s.io` создаются только через ресурс [NFSStorageClass](./cr.html#nfsstorageclass). Создание обычных ресурсов StorageClass для этого CSI-драйвера запрещено.
{{< /alert >}}

## Проверка конфигурации

Модулю требуется Kubernetes 1.30 или новее. ValidatingAdmissionPolicy защищают StorageClass и проверяют настройки NFSStorageClass на совместимость с ModuleConfig csi-nfs (Module при включённом Module v2). Отказ при приёме возвращается с HTTP 403 и текстом `ValidatingAdmissionPolicy '<name>' with binding '<name>' denied request: <message>`. Метаданные и статус класса можно менять и при некорректной конфигурации.

Для класса с включённым TLS или mTLS сертификаты из `spec.tlsParameters.ca` разбирает контроллер. Значение, которое проходит проверку формата ресурса, но не раскодируется в корректные сертификаты PEM, API принимает; контроллер устанавливает `status.phase: Failed` и условие `Ready=False` с причиной `InvalidConfiguration` и текстом ошибки и не создаёт и не обновляет StorageClass.

## Системные требования и рекомендации

### Требования

Перед использованием модуля убедитесь в следующем:

- Используйте стоковые ядра, поставляемые вместе с [поддерживаемыми дистрибутивами](/products/kubernetes-platform/documentation/v1/supported_versions.html#linux);
- Убедитесь, что NFS-сервер корректно настроен и запущен:
  - Для модулей DKP, в настройках которых используется StorageClass, может потребоваться разрешить доступ клиентам с root-правами. В Linux это реализуется через опцию `no_root_squash`. В других операционных системах и СХД аналогичная настройка может иметь иное название;
  - Для хранилища виртуальных дисков в [Deckhouse Virtualization Platform](/products/virtualization-platform/documentation/) опция `no_root_squash` обязательна.
- Для поддержки RPC-with-TLS ядро Linux на узлах должно быть собрано с опциями `CONFIG_TLS` и `CONFIG_NET_HANDSHAKE`. Опция `CONFIG_NET_HANDSHAKE` обычно есть в ядрах 6.5 и новее. Проверенные операционные системы и ядра перечислены в [FAQ](./faq.html#на-каких-операционных-системах-и-ядрах-работает-rpc-with-tls).
- Для работы со снимками томов требуется модуль [storage-foundation](/modules/storage-foundation/). Без него остальная функциональность модуля работает штатно, а VolumeSnapshotClass не создаётся.

### Рекомендации

Чтобы поды модуля перезапускались при изменении [параметра `tlsParameters`](./configuration.html#parameters-tlsparameters), убедитесь, что включён модуль [`pod-reloader`](/modules/pod-reloader/) (включён по умолчанию).

## Ограничения

### Inline-тома

Inline-том CSI драйвера `nfs.csi.k8s.io` (том `csi` в спецификации пода) не может смонтировать NFS-сервер внутри кластера: если адрес сервера попадает в сеть подов или сервисов кластера, под не запускается с ошибкой `PermissionDenied`. Узловой плагин монтирует с узла, и сервер в кластере, который пускает узлы, иначе отдал бы всё, что экспортирует, любому поду, знающему его адрес. Такой сервер монтируйте через PersistentVolume класса `NFSStorageClass`. Inline-тома серверов вне кластера работают как раньше.

### Создание снимков томов

При создании снимков NFS-томов важно понимать схему их создания и связанные ограничения. По возможности избегайте использования снимков в `csi-nfs`:

1. CSI-драйвер создаёт снимок на уровне NFS-сервера.
1. Для этого используется tar, которым упаковывается содержимое тома, со всеми ограничениями, могущими возникнуть из-за этого.
1. **Перед созданием снимка обязательно остановите рабочую нагрузку** (поды), использующую NFS-том.
1. NFS не обеспечивает атомарность операций на уровне файловой системы при создании снимка.

### Ограничения режима RPC-with-TLS

Для режима RPC-with-TLS действуют следующие ограничения:

- Для политики безопасности `mtls` узел предъявляет один клиентский сертификат на всех монтированиях: выпущенный модулем или заданный в `tlsParameters.mtls`.
- Один NFS-сервер не может одновременно работать в разных режимах безопасности: `tls`, `mtls` и стандартный режим (без TLS).
- Для RPC-with-TLS используется общий узловой сервис `tlshd` модуля `storage-foundation`. Маскированием хостового сервиса и готовностью управляет `storage-foundation`; не запускайте на узлах дополнительный `tlshd`.

## Быстрый старт

Все команды выполняйте на машине с доступом к API Kubernetes с правами администратора.

### Включение модуля

Выполните следующие шаги:

1. [Включите модуль `csi-nfs`](/modules/csi-nfs/configuration.html#enable). Это приведёт к тому, что на всех узлах кластера будет:
   - зарегистрирован CSI-драйвер;
   - запущены служебные поды компонентов `csi-nfs`.

1. Дождитесь, когда модуль перейдёт в состояние `Ready`:

   ```shell
   d8 k get module csi-nfs -w
   ```

### Создание StorageClass

Для создания StorageClass используйте ресурс [NFSStorageClass](./cr.html#nfsstorageclass). Пример:

```shell
d8 k apply -f - <<EOF
apiVersion: storage.deckhouse.io/v1alpha1
kind: NFSStorageClass
metadata:
  name: nfs-storage-class
spec:
  connection:
    host: 10.223.187.3
    share: /
    nfsVersion: "4.1"
  reclaimPolicy: Delete
  volumeBindingMode: WaitForFirstConsumer
  workloadNodes:
    nodeSelector:
      matchLabels:
        storage: "true"
EOF
```

Управляющие поды CSI-драйвера размещаются на узлах кластера согласно суммаризации [параметра `workloadNodes`](./cr.html#nfsstorageclass-v1alpha1-spec-workloadnodes) всех NFSStorageClass. При отсутствии параметра `workloadNodes` в NFSStorageClass полезная нагрузка будет размещена на всех узлах. Для класса с TLS всегда исключаются [узлы без поддержки RPC-with-TLS](./faq.html#на-каких-операционных-системах-и-ядрах-работает-rpc-with-tls).

Для каждого PV будет создаваться каталог `<директория из share>/<имя PV>`. Чтобы называть каталоги по PVC, используйте параметр `spec.connection.subDir`, см. [FAQ](./faq.html#как-задать-имя-каталога-тома-на-nfs-сервере).
