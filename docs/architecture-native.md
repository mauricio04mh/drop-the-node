# Arquitectura de la versión nativa

Qué procesos forman la versión nativa, en Go, y cómo se comunican. La del prototipo sobre Ray está en [architecture.md](architecture.md). Las razones de cada pieza están en [decisions.md](decisions.md); este documento describe lo que hay y cómo se comprobó.

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="architecture-native-dark.png">
  <img alt="Diagrama de la versión nativa: en una máquina anfitriona, a la izquierda los clientes (orden dtn con ffmpeg y administración) y las herramientas del operador (cluster.sh, dtn-certs, Docker y dtn-faults); a la derecha, dentro de la red dtn-net, cinco nodos, cada uno con su supervisor dtn-node, su almacén dtn-store y su disco. Los clientes abren una conexión con cada almacén, los almacenes forman una malla entre sí, y dos líneas discontinuas marcan los límites de confianza." src="architecture-native-light.png">
</picture>

## Cómo leer el diagrama

- **Cada tarjeta es un proceso** del sistema operativo, con el ejecutable con que aparece en el sistema.
- **Cada flecha continua es una conexión observada**, gRPC sobre TLS mutuo, en el sentido de la petición. Los puntos marcan el proceso que abre la conexión. Las flechas de dentro de un nodo son las de un proceso padre a su hijo y la escritura en el disco.
- **Las flechas discontinuas** son acciones del operador desde la máquina anfitriona: arrancar, detener o dañar un nodo. No son operaciones del sistema.
- **Las líneas rojas discontinuas son límites de confianza** (ver «Límites de confianza»).
- **Etiquetas de origen:** *Nuestro código*, *Externo* (herramientas de terceros) o *Docker* (un contenedor de usar y tirar).

Los procesos y las conexiones se observaron con el sistema en marcha, no se dedujeron del código (ver «Cómo se observó»).

## Procesos

**Un nodo** es un contenedor con su red, su IP fija en `dtn-net` (`10.77.0.11` a `10.77.0.15`) y su volumen de datos (ver «Qué es un nodo» en decisions.md). Dentro hay exactamente dos procesos:

- **Supervisor** (`dtn-node`, PID 1 del contenedor): arranca el almacén, espera a que termine y lo vuelve a arrancar, con una espera que crece si cae enseguida. Si el supervisor muere, muere el contenedor: es la caída del nodo entero. Código: `cmd/dtn-node`.
- **Almacén** (`dtn-store`, hijo del supervisor): escucha en `:7400`. Guarda los objetos en su disco con `fsync` y comprueba su hash; comprueba el papel de quien pide; repara las réplicas que faltan y borra sus propias copias sin uso. La reparación corre dentro de cada almacén, no en un proceso aparte. Código: `cmd/dtn-store`, `internal/store`, `internal/rpc`, `internal/repair`.
- **Disco**: el volumen `dtn-data-store-N`, montado en `/data`. El almacén toma sobre él un bloqueo exclusivo (`flock`) para que nunca escriban dos procesos en la misma carpeta.

**Clientes**, procesos que lanza una persona en la máquina anfitriona, fuera de los nodos:

- **Orden `dtn`**: un proceso por orden. Sube, busca, lista, reproduce o retira, y termina. Lleva dentro todo lo que hace tolerante al sistema: elegir réplicas, detectar fallos, pedir una segunda copia y cambiar de fuente. Código: `cmd/dtn`, `internal/client`, `internal/cluster`, `internal/detector`, `internal/playback`.
- **ffmpeg y ffprobe**: procesos hijos de `dtn`. Al subir comprueban el audio y lo recodifican a Opus en segmentos de 2 s; al reproducir decodifican los segmentos a muestras PCM. Código: `internal/media`.
- **Administración** (`dtn-admin`): un contenedor de usar y tirar que `cluster.sh` lanza dentro de `dtn-net`, con la primera IP libre que da Docker, para `status`, `stats` y `trace`.

**Herramientas del operador**, en la máquina anfitriona:

- **`cluster.sh`**: crea la red, los nodos y sus volúmenes, entrega a cada nodo su certificado, provoca los fallos del modelo de fallos y reúne los registros. Código: `deploy/cluster.sh`.
- **`dtn-certs`**: crea la autoridad de certificación y un certificado por nodo y por papel, en un contenedor sin red. La clave de la autoridad se queda en `deploy/certs`.
- **Docker Engine**: arranca y detiene los contenedores. Los nodos se crean con `--restart no`, así que Docker nunca relanza un nodo por su cuenta: dentro del nodo relanza el supervisor, y un nodo caído vuelve solo con `cluster.sh start`.
- **`dtn-faults`**: un contenedor de usar y tirar que entra en la red de un nodo para cambiarla con `tc netem` (retraso, pérdida) y `nft` (partición, mute). Así los nodos no necesitan privilegios de red.

## Comunicación

| De | A | Qué |
|---|---|---|
| `dtn` | Cada almacén | Una conexión por almacén, las 5 desde el principio de la orden. Al conectarse comprueba el nombre y el papel del certificado, y en `ping` S, N y la versión del protocolo. Después: `put` al subir, `get` al reproducir, `search` y `tombstones` al buscar, listar y empezar a reproducir. A cuáles pide cada cosa lo decide `internal/cluster`. |
| `dtn-admin` | Cada almacén | Una conexión por almacén y por orden: `ping` para `status` y `stats` para las estadísticas. Solo el papel `admin` puede pedir `stats`. |
| Almacén | Cada uno de los otros 4 | Una conexión persistente con cada uno, abierta por cada lado: entre dos almacenes hay dos. `survey` en cada ronda de reparación; `put` cuando repone una réplica, después de leer el objeto de su propio disco. Al arrancar abre además una conexión breve con cada uno para comprobar nombre, S y N, y la cierra. |
| Supervisor | Almacén | Lo arranca como hijo, espera a que termine y lo relanza. Si el supervisor muere, el sistema operativo mata al almacén con él. |
| Almacén | Disco | Escritura atómica con `fsync`, bloqueo de la carpeta y comprobación de hash en segundo plano. |
| `dtn` | ffmpeg, ffprobe | Al subir, por archivos: ffmpeg lee el original y deja los segmentos en una carpeta temporal. Al reproducir, por tuberías: `dtn` le escribe los segmentos y lee las muestras. |
| `cluster.sh` | Docker | Fuera del sistema: `docker start` y `kill` (nodo), `docker exec ... pkill` (caída o congelación del almacén), `docker cp` (el certificado de cada nodo), `docker logs` (registros para `trace`). |
| `dtn-faults` | Red de un nodo | Fuera del sistema: reglas de `tc` y `nft` dentro del espacio de red del nodo. |

Todos los procesos leen el mismo archivo de miembros, `deploy/members.json`, que da la dirección de cada almacén. En los nodos está montado de solo lectura.

## Límites de confianza

El modelo de confianza está en «Quién puede hacer qué» (decisions.md). En el diagrama hay tres zonas:

| Zona | Quién | Qué se le permite | Dónde se comprueba |
|---|---|---|---|
| Máquina anfitriona | El operador: `cluster.sh`, `dtn-certs`, Docker | Todo: arrancar, detener y dañar nodos, y emitir certificados. Quien la controla controla el sistema. | En ningún sitio: es el supuesto de partida. |
| Zona de los almacenes | Procesos con certificado de papel `store` | `survey`, `inventory` y escribir cualquier clase de objeto. Se supone que pueden caer o colgarse, pero no mentir. | Al abrir la conexión, el nombre del certificado debe ser el que el archivo de miembros da a esa dirección (`internal/identity`, `rpc.Dial`). |
| Clientes | `listener`, `uploader`, `curator`, `admin` | Solo lo que su papel permite. Un cliente no es de confianza más allá de su papel. | En cada petición, en el almacén: la tabla `callers` y `MayPut` de `internal/rpc/access.go`, aplicadas en `internal/rpc/server.go`. Lo que no está permitido termina en `Forbidden`, sin ningún efecto. |

Cada flecha continua que entra en la zona de los almacenes cruza un límite: lleva TLS mutuo, y el almacén comprueba el papel antes de atender la petición. Ninguna conexión llega a una operación sin un certificado firmado por la autoridad del sistema: el almacén exige el certificado del cliente al abrir la conexión (`tls.RequireAndVerifyClientCert`). Nadie puede pedir a un almacén que borre: esa petición no existe en la red.

## Qué es nuestro y qué pone el entorno

Ya no hay middleware que decida por el sistema. Lo que en el prototipo ponía Ray está ahora en código propio o en una pieza que no decide nada:

| Lo ponía Ray | En la versión nativa |
|---|---|
| Encontrar un almacén por su nombre (`gcs_server`) | Archivo de miembros estático y saludo que comprueba nombre, S y N (`internal/members`, `internal/rpc`) |
| Arrancar y relanzar un almacén caído (`raylet`, `max_restarts`) | Supervisor propio en cada nodo (`cmd/dtn-node`) |
| Transporte de cada llamada | gRPC sin reintentos automáticos ni reparto de carga: a qué almacén va cada petición lo decide el cliente (`internal/rpc`) |
| Un agente de reparación único | La reparación dentro de cada almacén (`internal/repair`) |
| Nada (no había identidad) | TLS mutuo con el papel en el certificado (`internal/identity`) |

Docker solo da a cada nodo su red, su IP y su disco, y nunca relanza un nodo. gRPC y la biblioteca TLS de Go llevan los bytes y comprueban los certificados.

## Qué cae junto

- **El almacén:** cae su proceso y nada más. El supervisor lo relanza en 0,1 s; el almacén reconstruye su índice desde el disco y vuelve con una encarnación nueva. Los demás almacenes y los clientes reconectan solos.
- **El supervisor:** cae el nodo entero, porque es el PID 1 del contenedor y el almacén muere con él.
- **El nodo** (`cluster.sh kill`): cae su almacén, y con él una de las 3 copias de una parte de los objetos. Los clientes siguen con las otras copias. Pasados `DTN_STORE_LOST_SECONDS` sin respuesta, los demás almacenes lo dan por perdido y reponen sus réplicas. Nadie lo vuelve a arrancar: vuelve con `cluster.sh start`, con su disco.
- **Un cliente:** cae ese cliente y lo que estaba haciendo. Una subida a medias no deja nada visible, porque el manifiesto se escribe al final. Los almacenes y los demás clientes siguen.
- **La máquina anfitriona:** caen los cinco nodos y los clientes a la vez. Los nodos son independientes para las caídas de proceso, de nodo y de red que se provocan, no para un fallo de la máquina (supuesto de «Qué es un nodo»).

## Cómo se observó

El 27 de diciembre de 2026, en Linux x86-64 con Docker 29.10.2, sobre el commit `45203f3` (`feat/native-tls`, hoy en `main` por el PR #38), con los parámetros por defecto. Los fallos de red se comprobaron el 29 de diciembre sobre `main` (`d8c8712`), sin cambios en `native/` desde `45203f3`. Desde `native/`:

```bash
deploy/cluster.sh up
eval "$(deploy/cluster.sh env uploader)"
dtn upload tono.wav --title "Tono de prueba" --artist DTN --license CC0-1.0
eval "$(deploy/cluster.sh env listener)"
dtn play TRACK_ID --headless &  dtn search tono;  dtn list
deploy/cluster.sh stats;  deploy/cluster.sh status
deploy/cluster.sh kill store-4      # esperar a que lo den por perdido
deploy/cluster.sh start store-4;  deploy/cluster.sh crash store-2
deploy/cluster.sh partition store-1,store-2 store-3,store-4,store-5
deploy/cluster.sh heal
```

Lo que se miró y lo que se vio:

- **Procesos** (`docker top dtn-store-N`): en cada nodo, `dtn-node` con PID 1 y `dtn-store` como hijo. Tras `crash store-2`, otro `dtn-store` con el mismo padre, arrancado a los 100 ms, con encarnación 2 en `status`.
- **Sockets de cada proceso** (`/proc/PID/net/tcp` y los descriptores de `/proc/PID/fd`): cada almacén escucha en `:7400` y tiene 8 conexiones establecidas, una abierta por él hacia cada uno de los otros 4 y una abierta por cada uno de ellos. Cada orden `dtn` tiene 5, una por almacén. ffmpeg no tiene ningún socket: al reproducir solo tiene tuberías con `dtn`.
- **Aperturas de conexión** (`tcpdump` en el puente de `dtn-net`, solo paquetes SYN): `stats` y `status` abren cada uno una conexión a cada almacén desde el contenedor de administración (`10.77.0.2`, la primera IP libre); `search` abre 5 desde `10.77.0.1`. Tras `crash store-3`, el almacén nuevo abre 2 conexiones con cada uno de los otros 4 (la comprobación del arranque y la persistente) y cada uno de ellos abre 1 con él.
- **Peticiones** (registros de los almacenes, campos `call`, `caller` y `peer`): de los clientes, `put` y `tombstones` (papel `uploader`) y `get`, `search` y `tombstones` (papel `listener`); entre almacenes, `survey`. Tras `kill store-4`, los cuatro restantes registraron `store lost` y se enviaron entre sí `put` con papel `store` para reponer las réplicas. Los almacenes no registran `ping` ni `stats`.
- **Herramientas del operador** (`docker events`): `cluster.sh up` lanza `dtn-certs` en un contenedor con `--network none` antes de crear los nodos. `partition` y `heal` lanzan un contenedor `dtn-faults` por nodo; con la partición, la tabla `dtn_partition` aparece en la red del nodo (`nsenter … nft list tables`) y `heal` la quita. `netem` no se pudo observar: el núcleo del entorno no tiene `netem` (`Specified qdisc kind is unknown`); la flecha usa el mismo contenedor `dtn-faults`.
- **TLS mutuo** (`openssl s_client` contra `10.77.0.11:7400`): el almacén presenta el certificado `store/store-1`, firmado por `drop-the-node authority`, y pide un certificado al cliente. Los certificados llevan su identidad como `dtn://PAPEL/NOMBRE`.
