# Arquitectura de la versión nativa

Qué procesos forman la versión nativa, en Go, y cómo se comunican. La del prototipo sobre Ray está en [architecture.md](architecture.md). Las razones de cada pieza están en [decisions.md](decisions.md); este documento describe lo que hay y cómo se comprobó.

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="architecture-native-dark.png">
  <img alt="Diagrama de la versión nativa: en una máquina anfitriona, a la izquierda los clientes (orden dtn, panel web con su navegador y administración, más ffmpeg y la tarjeta de sonido) y las herramientas del operador (cluster.sh, dtn-certs, Docker y dtn-faults); a la derecha, dentro de la red dtn-net, cinco nodos, cada uno con su supervisor dtn-node, su almacén dtn-store y su disco. Los clientes abren una conexión con cada almacén, los almacenes forman una malla entre sí por la que se sondean y se reparan, y dos líneas discontinuas marcan los límites de confianza." src="architecture-native-light.png">
</picture>

## Cómo leer el diagrama

- **Cada tarjeta es un proceso** del sistema operativo, con el ejecutable con que aparece en el sistema. Las excepciones son los discos y la tarjeta de sonido, que son lo que esos procesos usan.
- **Las flechas continuas más marcadas, entre los clientes y los almacenes y entre almacenes, son conexiones de red:** gRPC sobre TLS mutuo, en el sentido de la petición. Los puntos marcan el proceso que abre la conexión.
- **Las flechas continuas más tenues no salen de la máquina:** un proceso que arranca a otro (`dtn` a `ffmpeg`, el supervisor al almacén, `cluster.sh` a sus herramientas), el navegador que pide la página al panel, `dtn` que envía las muestras a la tarjeta de sonido o un almacén que escribe en su disco.
- **La administración** está dibujada junto a los clientes porque es uno de ellos: habla con los almacenes con su certificado. Su contenedor, sin embargo, corre dentro de `dtn-net`.
- **Las flechas discontinuas** son acciones del operador desde la máquina anfitriona: arrancar, detener o dañar un nodo. No son operaciones del sistema. Una sale del panel, que con `--faults` ejecuta las mismas órdenes.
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
- **Panel web** (`dtn panel`): la misma orden `dtn`, que se queda en marcha y sirve una página en `127.0.0.1`. Hacia los almacenes es un cliente más. Si se arranca con `--faults`, además ejecuta `cluster.sh` para provocar fallos, como haría el operador desde una terminal. Código: `internal/panel`.
- **ffmpeg y ffprobe**: procesos hijos de `dtn`. Al subir comprueban el audio y lo recodifican a Opus en segmentos de 2 s; al reproducir decodifican los segmentos a muestras PCM, que `dtn` envía a la tarjeta de sonido si se compiló con ella (ver «Salida de audio» en decisions.md). Código: `internal/media`, `internal/playback`.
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
| `dtn panel` | Cada almacén | Lo mismo que `dtn`, con una conexión por almacén **y por certificado**: 5 con el de quien escucha, y 5 más por cada uno que se añade con `--with`. Con la vista «Sistema» abierta, además `ping` a cada almacén cada 2 s, para mostrar cuáles responden. |
| Navegador | `dtn panel` | HTTP en `127.0.0.1`: la página, las órdenes, el estado de los almacenes y los eventos de la reproducción. |
| `dtn` y `dtn panel` | Tarjeta de sonido | Las muestras PCM, con PortAudio, dentro del mismo proceso. Solo si `dtn` se compiló con sonido y no se pide `--headless`. |
| `dtn-admin` | Cada almacén | Una conexión por almacén y por orden: `ping` para `status` y `stats` para las estadísticas. Solo el papel `admin` puede pedir `stats`. |
| Almacén | Cada uno de los otros 4 | Una conexión persistente con cada uno, abierta por cada lado: entre dos almacenes hay dos. `ping` cada `DTN_PROBE_INTERVAL_SECONDS` (5 s), que es como se descubre que uno se ha perdido; `survey` en cada ronda de reparación; `put` cuando repone una réplica, después de leer el objeto de su propio disco. Al arrancar abre además una conexión breve con cada uno para comprobar nombre, S y N, y la cierra. |
| Supervisor | Almacén | Lo arranca como hijo, espera a que termine y lo relanza. Si el supervisor muere, el sistema operativo mata al almacén con él. |
| Almacén | Disco | Escritura atómica con `fsync`, bloqueo de la carpeta y comprobación de hash en segundo plano. |
| `dtn` | ffmpeg, ffprobe | Al subir, por archivos: ffmpeg lee el original y deja los segmentos en una carpeta temporal. Al reproducir, por tuberías: `dtn` le escribe los segmentos y lee las muestras. |
| `cluster.sh` | Docker | Fuera del sistema: `docker start` y `kill` (nodo), `docker exec ... pkill` (caída o congelación del almacén), `docker cp` (el certificado de cada nodo), `docker logs` (registros para `trace`). |
| `dtn-faults` | Red de un nodo | Fuera del sistema: reglas de `tc` y `nft` dentro del espacio de red del nodo. |

Todos los procesos leen el mismo archivo de miembros, `deploy/members.json`, que da la dirección de cada almacén. En los nodos está montado de solo lectura. Lo lee cada proceso una vez, al arrancar: si el archivo se pierde, lo que está en marcha sigue funcionando, pero no se puede arrancar nada nuevo hasta recuperarlo. No decide nada ni cambia, así que basta con copiarlo; con los nodos en máquinas distintas, cada una tendría su copia.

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

Con los cinco nodos en marcha y los parámetros por defecto, en una máquina virtual con Linux x86-64 y Docker 29.10.2, se subió una pista, se reprodujo, se buscó y se provocaron los fallos de cada clase: caída de un nodo, caída de un proceso y partición. Mientras tanto se miró, desde fuera de los programas:

| Qué se miró | Con qué | Qué se vio |
|---|---|---|
| Procesos de cada nodo | `docker top` | `dtn-node` con PID 1 y `dtn-store` como hijo. Al matar el almacén, otro con el mismo padre a los 100 ms y con una encarnación más. |
| Conexiones abiertas | `/proc/PID/net/tcp` | Cada almacén escucha en `:7400` y tiene 8 conexiones: 4 que abre él y 4 que abren los demás. Cada orden `dtn`, 5. `ffmpeg`, ninguna. |
| Quién abre cada conexión | `tcpdump` en la red de los nodos | `dtn` y `dtn-admin` abren una con cada almacén. Un almacén relanzado abre dos con cada uno de los demás, la de comprobación y la persistente. |
| Conexiones del panel | `ss`, con los cinco nodos como procesos locales | Con tres certificados, 15: tres con cada almacén. Solo escucha en `127.0.0.1:8410`. |
| Qué se piden | Registros de los almacenes | De los clientes, `put`, `get`, `search` y `tombstones`, cada una con su papel. Entre almacenes, `survey` y, tras apagar un nodo, `put` para reponer sus copias. |
| Herramientas del operador | `docker events` | `dtn-certs` corre en un contenedor sin red. `partition` y `heal` lanzan un contenedor `dtn-faults` por nodo. |
| TLS mutuo | `openssl s_client` | El almacén presenta el certificado `store/store-1`, firmado por la autoridad del sistema, y pide uno al cliente. |

Los registros no muestran `ping` ni `stats`, que no se anotan para no llenarlos: que existen se ve en el código (`internal/repair`, `cmd/dtn-admin`). Tampoco se observó la flecha de `tc netem`, porque el núcleo de esa máquina no lo tenía. La salida a la tarjeta de sonido se comprobó de oído, y la flecha de `--faults`, usando los botones del panel.
