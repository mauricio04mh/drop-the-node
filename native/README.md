# Versión nativa

Implementación de drop-the-node en Go, sin middleware distribuido: la replicación, la detección de fallos, el cambio de réplica y la reparación son código de este directorio. De fuera vienen el transporte (gRPC sobre TLS), la recodificación (`ffmpeg`) y el sonido (PortAudio).

Cinco nodos, cada uno un contenedor de Docker con su dirección, su disco y un almacén, y la orden `dtn`, que se ejecuta en la máquina y habla directamente con ellos. Aguanta dos caídas a la vez.

## Requisitos

- Linux. La orden `dtn` se conecta a las direcciones de los contenedores, que con Docker Desktop (macOS y Windows) no son accesibles desde la máquina.
- Docker, con permiso para usarlo sin `sudo`. Los nodos los crea un guion propio, sin Docker Compose.
- Go 1.26.
- `ffmpeg` y `ffprobe` con el codificador `libopus` (`sudo apt install ffmpeg`). Otra versión puede producir otros bytes, y por tanto otro identificador, para el mismo archivo.
- Para que suene por los altavoces, PortAudio y un compilador de C (`sudo apt install portaudio19-dev gcc`). Sin ellos, `dtn` funciona igual, pero no suena.

## Arrancar

Todas las órdenes de esta guía se ejecutan desde `native/`.

```bash
deploy/cluster.sh up        # crea la imagen, los certificados y los cinco nodos
```

Termina cuando los cinco responden, y muestra una tabla con todos en `up`. La primera vez tarda más, porque descarga las dependencias.

```bash
CGO_ENABLED=1 go build -tags portaudio -o bin/ ./cmd/dtn    # con sonido
go build -o bin/ ./cmd/dtn                                  # sin sonido
```

Basta con una de las dos.

## Usar

Cada operación necesita un certificado cuyo papel la permita. `cluster.sh up` crea uno por papel, y `cluster.sh env` prepara la terminal para usarlo:

```bash
eval "$(deploy/cluster.sh env uploader)"
bin/dtn upload cancion.flac --title "Canción" --artist "Ana" --license CC-BY-4.0   # imprime el TRACK_ID

eval "$(deploy/cluster.sh env listener)"
bin/dtn list
bin/dtn search ana
bin/dtn play TRACK_ID               # Ctrl-C la detiene
bin/dtn play TRACK_ID --headless    # el mismo reloj y los mismos eventos, sin sonido

eval "$(deploy/cluster.sh env curator)"
bin/dtn withdraw TRACK_ID --reason "sin licencia"
bin/dtn withdraw TRACK_ID --reason "título equivocado" --only-track   # solo esta pista, para corregir sus datos
```

| Papel | Buscar, listar y reproducir | Subir | Retirar | Estadísticas de los almacenes |
|---|---|---|---|---|
| `listener` | sí | | | |
| `uploader` | sí | sí | | |
| `curator` | sí | | sí | |
| `admin` | sí | | | sí |

Las licencias admitidas son `CC0-1.0`, `CC-BY-4.0`, `CC-BY-SA-4.0`, `CC-BY-NC-4.0` y `public-domain`. Todas las órdenes admiten `--json`, y el código de salida dice cómo terminó la operación ([contrato](../docs/contract.md), § 6). Los parámetros son variables `DTN_*` («Parámetros», en las [decisiones](../docs/decisions.md)); las de los almacenes se leen al crear los nodos, así que para cambiarlas hay que hacer `down` y `up`.

## Panel web

```bash
eval "$(deploy/cluster.sh env listener)"
bin/dtn panel --with uploader --with curator --faults deploy/cluster.sh
```

Y abrir http://127.0.0.1:8410. Hace lo mismo que `dtn`, muestra qué almacén entrega cada segmento y tiene un botón para cada fallo. El sonido sale del proceso `dtn`, no del navegador. Cómo se usa: [guía del panel](../docs/panel.md).

## Ver cómo aguanta dos fallos

Con una pista de un minuto o más sonando, desde otra terminal:

```bash
deploy/cluster.sh kill store-3      # un nodo se apaga
deploy/cluster.sh freeze store-4    # el almacén de otro se cuelga
deploy/cluster.sh status            # tres en marcha
```

La pista sigue sonando y al terminar el resumen dice `0 stalls`. A los 60 s sin responder, los demás dan a esos almacenes por perdidos y vuelven a hacer sus copias. Para devolverlos:

```bash
deploy/cluster.sh start store-3
deploy/cluster.sh resume store-4
```

| Orden | Fallo |
|---|---|
| `kill`, `start` | Un nodo se apaga y vuelve con su disco |
| `crash` | Muere solo el almacén; su supervisor lo relanza |
| `freeze`, `resume` | El almacén se cuelga y sigue |
| `lose-disk` | El nodo vuelve con el disco vacío |
| `corrupt` | Cambia un byte de una copia |
| `partition` | La red se parte entre grupos de nodos |
| `netem` | Lo que envía un nodo se retrasa o se pierde |
| `mute` | Un nodo recibe, pero nada de lo que envía llega |
| `heal` | La red vuelve a estar bien |

`deploy/cluster.sh` sin argumentos explica cada una.

## Observar

```bash
deploy/cluster.sh stats          # carga, rechazos, latencias y reparación de cada almacén
deploy/cluster.sh logs           # los registros de todos los nodos
deploy/cluster.sh trace OP_ID    # una operación, en orden, por el cliente y todos los nodos
```

Cada operación tiene un `op_id`, que está en todas las líneas que registra. El cliente escribe las suyas en `logs/dtn.log`; con `-v` se ven también en la terminal.

## Parar

```bash
deploy/cluster.sh down    # quita los nodos y la red; los datos se conservan
deploy/cluster.sh wipe    # además, borra los datos
```

## Pruebas

```bash
make test    # todos los paquetes, sin Docker
make race    # lo mismo, con el detector de carreras
make lint    # formato, go vet y staticcheck
make e2e     # contra nodos reales, con caídas y particiones
```

- `make e2e` usa los mismos nodos que `cluster.sh up`: los para y los crea de nuevo, así que no se puede usar el sistema mientras tanto. Tarda unos 20 minutos y al terminar deja los nodos en marcha; `deploy/cluster.sh down` los quita. No borra las pistas que hubiera, porque las pruebas que vacían discos usan otros volúmenes.
- Un caso de `make e2e` y `make load`, `TestLoad` con 32 oyentes de la misma pista, puede fallar con «one store served 31% of the reads». Es un objetivo que no siempre se cumple, no un error de los datos (E4).
- `make lint` necesita `staticcheck` (`go install honnef.co/go/tools/cmd/staticcheck@latest`).
- Las órdenes anteriores compilan sin sonido. Lo que usa la tarjeta se prueba aparte: `CGO_ENABLED=1 go test -tags portaudio ./internal/playback`.
- Las [pruebas de contrato](../tests/contract/README.md) son las mismas para esta versión y para el prototipo.

Los experimentos están en [`docs/experiments/`](../docs/experiments/), y cada uno dice cómo se repite. Tienen orden propia:

- `make pairs`: E3, todos los pares de fallos, unos 20 minutos. Los casos que los pares no cubren son `make pairs-defaults`, `pairs-catalogue`, `pairs-repair` y `pairs-network`.
- `make load`: E4, muchos clientes, sobrecarga y operaciones en conflicto, unos 17 minutos.
- `make tune`: E5, los valores de cuatro parámetros, unas dos horas y media. Señala como fallo que con 10 MB/s no se recuperan las copias: es lo que se espera.

## Estructura

```text
native/
├── cmd/
│   ├── dtn/          la orden del cliente, con el panel
│   ├── dtn-node/     primer proceso de cada nodo: relanza el almacén si cae
│   ├── dtn-store/    un almacén
│   ├── dtn-admin/    estado, estadísticas y trazas
│   └── dtn-certs/    autoridad y certificados
├── deploy/           cluster.sh, la imagen de los nodos y el archivo de miembros
├── internal/
│   ├── store/        disco, integridad, límites de carga y estadísticas de un almacén
│   ├── repair/       sondeos, reposición de copias y limpieza, dentro de cada almacén
│   ├── rpc/          servidor y conexión gRPC, y qué permite cada papel
│   ├── cluster/      replicación en el cliente: a qué almacenes escribir y de cuál leer
│   ├── detector/     sospecha de los almacenes lentos
│   ├── client/       subir, buscar, retirar y abrir una pista
│   ├── playback/     ventana, reloj, cortes y altavoces
│   ├── panel/        el panel web
│   ├── media/        ffmpeg
│   ├── placement/    en qué almacenes va cada objeto
│   ├── objects/, canon/, ids/    manifiestos, lápidas, JSON canónico e identificadores
│   ├── members/, identity/, config/, logs/, dtnerr/    miembros, certificados, parámetros, registros y errores
│   └── testcluster/, testcerts/, testvectors/    apoyo de las pruebas
├── proto/            la interfaz entre procesos (Protocol Buffers)
├── testdata/         identificadores y manifiestos del prototipo, para comprobar que son los mismos
└── tests/            pruebas y experimentos con nodos reales
```

Cómo encajan estas piezas: [arquitectura](../docs/architecture-native.md).
